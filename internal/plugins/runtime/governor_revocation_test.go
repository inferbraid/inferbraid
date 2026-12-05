package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	dprev "github.com/inferbraid/inferbraid/internal/dataplane/revocations"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestGovernorCancellationDoesNotTripSharedBreaker(t *testing.T) {
	g := newGovernor(Limits{MaxConcurrency: 1, QueueSize: 1, Breaker: BreakerLimits{
		FailureThreshold: 1, OpenFor: time.Hour,
	}})
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	entered := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, err := g.call(ctx, plugin.CallContext{}, false, func(ctx context.Context) (any, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		})
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("callback did not start")
	}
	cancel(dprev.ErrRevoked)
	select {
	case err := <-result:
		if !errors.Is(err, dprev.ErrRevoked) {
			t.Fatalf("cancelled callback = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("callback did not observe cancellation")
	}
	_, err := g.call(t.Context(), plugin.CallContext{}, false, func(context.Context) (any, error) { return nil, nil })
	if err != nil {
		t.Fatalf("revocation blocked a separate call to the shared mount: %v", err)
	}
}

func TestGovernorHostDenialDoesNotCountAsPluginFailure(t *testing.T) {
	g := newGovernor(Limits{Breaker: BreakerLimits{FailureThreshold: 2, OpenFor: time.Hour}})
	failure := errors.New("test plugin failure")
	fail := func(context.Context) (any, error) { return nil, failure }
	if _, err := g.call(t.Context(), plugin.CallContext{}, false, fail); !errors.Is(err, failure) {
		t.Fatalf("first plugin failure = %v", err)
	}
	_, err := g.call(t.Context(), plugin.CallContext{}, false, func(context.Context) (any, error) {
		return nil, hostCallError{dprev.ErrRevoked}
	})
	if !errors.Is(err, dprev.ErrRevoked) {
		t.Fatalf("host denial = %v", err)
	}
	if _, err := g.call(t.Context(), plugin.CallContext{}, false, fail); !errors.Is(err, failure) {
		t.Fatalf("host denial tripped the breaker: %v", err)
	}
	_, err = g.call(t.Context(), plugin.CallContext{}, false, fail)
	var blocked *plugin.Error
	if !errors.As(err, &blocked) || blocked.Code != "plugin_circuit_open" {
		t.Fatalf("host denial unexpectedly reset the failure count: %v", err)
	}
}

func TestGovernorTerminalCleanupDoesNotUseOrResetAdmissionBreaker(t *testing.T) {
	g := newGovernor(Limits{Breaker: BreakerLimits{FailureThreshold: 1, OpenFor: time.Hour}})
	failure := errors.New("test plugin failure")
	_, err := g.call(t.Context(), plugin.CallContext{}, false, func(context.Context) (any, error) { return nil, failure })
	if !errors.Is(err, failure) {
		t.Fatalf("admission failure = %v", err)
	}
	oldDeadline := plugin.CallContext{Deadline: time.Now().Add(-time.Minute)}
	_, err = g.call(t.Context(), oldDeadline, true, func(ctx context.Context) (any, error) {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) <= 0 || time.Until(deadline) > maxCleanupTimeout {
			return nil, errors.New("terminal cleanup did not receive a fresh bounded deadline")
		}
		return nil, nil
	})
	if err != nil {
		t.Fatalf("terminal cleanup with an open admission breaker: %v", err)
	}
	_, err = g.call(t.Context(), plugin.CallContext{}, false, func(context.Context) (any, error) { return nil, nil })
	var blocked *plugin.Error
	if !errors.As(err, &blocked) || blocked.Code != "plugin_circuit_open" {
		t.Fatalf("cleanup reset the admission breaker: %v", err)
	}
}
