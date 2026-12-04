package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type governor struct {
	workers chan struct{}
	slots   chan struct{}
	timeout time.Duration
	breaker *circuitBreaker
}

func newGovernor(raw Limits) *governor {
	limits := normalizeSpec(MountSpec{Limits: raw}).Limits
	return &governor{
		workers: make(chan struct{}, limits.MaxConcurrency),
		slots:   make(chan struct{}, limits.MaxConcurrency+limits.QueueSize),
		timeout: limits.Deadline,
		breaker: newCircuitBreaker(limits.Breaker),
	}
}

type callResult struct {
	value any
	err   error
}

func (g *governor) call(
	parent context.Context,
	call plugin.CallContext,
	fn func(context.Context) (any, error),
) (any, error) {
	probe, err := g.breaker.allow(time.Now())
	if err != nil {
		return nil, err
	}
	select {
	case g.slots <- struct{}{}:
	default:
		g.breaker.cancelProbe(probe)
		return nil, plugin.NewError(plugin.KindUnavailable, "plugin_overloaded", "plugin mount concurrency and queue are full")
	}

	ctx, cancel := callContext(parent, call, g.timeout)
	defer cancel()
	select {
	case g.workers <- struct{}{}:
	case <-ctx.Done():
		<-g.slots
		g.breaker.failure(probe, time.Now())
		return nil, timeoutError(ctx.Err())
	}

	resultCh := make(chan callResult, 1)
	var abandoned atomic.Bool
	go func() {
		result := invokeSafely(ctx, fn)
		<-g.workers
		<-g.slots
		if !abandoned.Load() {
			resultCh <- result
		}
	}()

	select {
	case result := <-resultCh:
		if isBreakerFailure(result.err) {
			g.breaker.failure(probe, time.Now())
		} else {
			g.breaker.success(probe)
		}
		return result.value, result.err
	case <-ctx.Done():
		abandoned.Store(true)
		g.breaker.failure(probe, time.Now())
		return nil, timeoutError(ctx.Err())
	}
}

func callContext(parent context.Context, call plugin.CallContext, timeout time.Duration) (context.Context, context.CancelFunc) {
	deadline := call.Deadline
	if timeout > 0 {
		configured := time.Now().Add(timeout)
		if deadline.IsZero() || configured.Before(deadline) {
			deadline = configured
		}
	}
	if inherited, ok := parent.Deadline(); ok && (deadline.IsZero() || inherited.Before(deadline)) {
		deadline = inherited
	}
	if deadline.IsZero() {
		ctx, cancel := context.WithCancel(parent)
		call.Deadline = time.Time{}
		return plugin.WithCall(ctx, call), cancel
	}
	call.Deadline = deadline
	ctx, cancel := context.WithDeadline(parent, deadline)
	return plugin.WithCall(ctx, call), cancel
}

func invokeSafely(ctx context.Context, fn func(context.Context) (value any, err error)) (result callResult) {
	defer func() {
		if recovered := recover(); recovered != nil {
			result.err = plugin.NewError(plugin.KindInternal, "plugin_panic", fmt.Sprintf("plugin callback panicked: %v", recovered))
		}
	}()
	result.value, result.err = fn(ctx)
	return result
}

func timeoutError(cause error) error {
	return plugin.WrapError(plugin.KindTimeout, "plugin_timeout", "plugin stage deadline exceeded", cause)
}

func isBreakerFailure(err error) bool {
	if err == nil {
		return false
	}
	var pluginErr *plugin.Error
	if !errors.As(err, &pluginErr) {
		return true
	}
	switch pluginErr.Kind {
	case plugin.KindBusinessReject, plugin.KindNoCapacity:
		return false
	default:
		return true
	}
}

type breakerState uint8

const (
	breakerClosed breakerState = iota
	breakerOpen
	breakerHalfOpen
)

type circuitBreaker struct {
	mu sync.Mutex

	threshold int
	openFor   time.Duration
	maxProbes int

	state       breakerState
	failures    int
	openedAt    time.Time
	activeProbe int
}

func newCircuitBreaker(limits BreakerLimits) *circuitBreaker {
	return &circuitBreaker{
		threshold: limits.FailureThreshold,
		openFor:   limits.OpenFor,
		maxProbes: limits.HalfOpenProbes,
	}
}

func (b *circuitBreaker) allow(now time.Time) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == breakerOpen {
		if now.Sub(b.openedAt) < b.openFor {
			return false, plugin.NewError(plugin.KindUnavailable, "plugin_circuit_open", "plugin mount circuit is open")
		}
		b.state = breakerHalfOpen
		b.activeProbe = 0
	}
	if b.state == breakerHalfOpen {
		if b.activeProbe >= b.maxProbes {
			return false, plugin.NewError(plugin.KindUnavailable, "plugin_circuit_open", "plugin mount half-open probe is busy")
		}
		b.activeProbe++
		return true, nil
	}
	return false, nil
}

func (b *circuitBreaker) success(probe bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if probe {
		b.activeProbe--
	}
	b.failures = 0
	b.state = breakerClosed
}

func (b *circuitBreaker) failure(probe bool, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if probe && b.activeProbe > 0 {
		b.activeProbe--
	}
	b.failures++
	if probe || b.failures >= b.threshold {
		b.state = breakerOpen
		b.openedAt = now
		b.activeProbe = 0
	}
}

func (b *circuitBreaker) cancelProbe(probe bool) {
	if !probe {
		return
	}
	b.mu.Lock()
	if b.activeProbe > 0 {
		b.activeProbe--
	}
	b.mu.Unlock()
}
