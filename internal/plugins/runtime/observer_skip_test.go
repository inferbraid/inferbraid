package runtime

import (
	"context"
	"errors"
	"testing"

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
