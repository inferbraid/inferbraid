package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type governor struct {
	observer bool
	workers  chan struct{}
	slots    chan struct{}
	timeout  time.Duration
	breaker  *circuitBreaker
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

// hostCallError marks a denial or cancellation imposed by the host rather
// than a failure of the plugin callback.
type hostCallError struct{ error }

const maxCleanupTimeout = 2 * time.Second

func (g *governor) call(
	parent context.Context,
	call plugin.CallContext,
	terminalCleanup bool,
	fn func(context.Context) (any, error),
) (any, error) {
	if parent.Err() != nil {
		return nil, context.Cause(parent)
	}
	var probe bool
	breaker := g.breaker
	timeout := g.timeout
	if terminalCleanup {
		// Held-lease cleanup is not gated by the health of new admission.
		// It still shares the mount's bounded worker and queue slots.
		breaker = nil
		call.Deadline = time.Time{}
		if timeout <= 0 || timeout > maxCleanupTimeout {
			timeout = maxCleanupTimeout
		}
	} else {
		var err error
		probe, err = breaker.allow(time.Now())
		if err != nil {
			return nil, err
		}
	}
	select {
	case g.slots <- struct{}{}:
	default:
		if breaker != nil {
			breaker.cancelProbe(probe)
		}
		return nil, plugin.NewError(plugin.KindUnavailable, "plugin_overloaded", "plugin mount concurrency and queue are full")
	}

	ctx, cancel := callContext(parent, call, timeout)
	defer cancel()
	canceled := func() error {
		if parent.Err() != nil {
			if breaker != nil {
				breaker.cancelProbe(probe)
			}
			return context.Cause(parent)
		}
		if breaker != nil {
			breaker.failure(probe, time.Now())
		}
		return timeoutError(ctx.Err())
	}
	select {
	case g.workers <- struct{}{}:
	case <-ctx.Done():
		<-g.slots
		return nil, canceled()
	}

	var result callResult
	if g.observer {
		// Delivery already runs off the request path. Do not detach a timed-out
		// callback from its server-wide quota or runtime pin across revisions.
		result = invokeSafely(ctx, fn)
		<-g.workers
		<-g.slots
		if ctx.Err() != nil {
			return nil, canceled()
		}
	} else {
		resultCh := make(chan callResult, 1)
		go func() {
			r := invokeSafely(ctx, fn)
			<-g.workers
			<-g.slots
			resultCh <- r
		}()
		select {
		case result = <-resultCh:
		case <-ctx.Done():
			return nil, canceled()
		}
	}
	if parent.Err() != nil {
		return nil, canceled()
	}
	if hostErr, ok := errors.AsType[hostCallError](result.err); ok {
		if breaker != nil {
			breaker.cancelProbe(probe)
		}
		return nil, hostErr.error
	}
	if breaker != nil {
		if isBreakerFailure(result.err) {
			breaker.failure(probe, time.Now())
		} else {
			breaker.success(probe)
		}
	}
	return result.value, result.err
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
