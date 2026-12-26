package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestObserverSkipPreservesFailure(t *testing.T) {
	for _, revoked := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(t.Context(), 0)
		cancel()
		r := &Ref{mount: &mount{spec: MountSpec{Stage: plugin.StageConsumeEvents, Fallback: FallbackSkip, Revoked: revoked}}}
		_, err := r.ConsumeEvents(ctx, plugin.CallContext{}, plugin.EventBatch{Events: []plugin.Event{{}}})
		if err == nil || r.DegradedCount() != 1 || errors.Is(err, context.DeadlineExceeded) == revoked {
			t.Fatalf("revoked=%v err=%v degraded=%d", revoked, err, r.DegradedCount())
		}
	}
}

func TestObserverGovernorRetainsCanceledWorker(t *testing.T) {
	g := newGovernor(Limits{MaxConcurrency: 1})
	g.observer = true
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered, expired, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := g.call(ctx, plugin.CallContext{}, false, func(ctx context.Context) (any, error) {
			close(entered)
			<-ctx.Done()
			close(expired)
			<-release
			return nil, nil
		})
		done <- err
	}()
	<-entered
	cancel()
	<-expired
	select {
	case err := <-done:
		close(release)
		t.Fatalf("detached worker: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	if err := <-done; !errors.Is(err, context.Canceled) || len(g.workers) != 0 || len(g.slots) != 0 {
		t.Fatalf("drain: %v", err)
	}
}
