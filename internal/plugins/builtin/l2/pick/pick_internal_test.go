package pick

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// TestDiagnosticsPickIsReadOnly reproduces the state pollution where an
// Explain call incremented the same in-flight counter used by live traffic.
func TestDiagnosticsPickIsReadOnly(t *testing.T) {
	t.Parallel()
	inst, err := (Factory{}).Create(context.Background(), []byte(`{"mode":"highest","inflightPenalty":0.05}`))
	if err != nil {
		t.Fatal(err)
	}
	i := inst.(*instance)
	in := plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{{ID: "a"}, {ID: "b"}},
		AggregatedScores: []plugin.CandidateScore{
			{CandidateID: "a", Score: 1.0},
			{CandidateID: "b", Score: 0.98},
		},
	}

	liveCtx := plugin.WithCall(context.Background(), plugin.CallContext{
		RequestID: "live", Mode: plugin.CallModeLive,
	})
	first, err := i.Pick(liveCtx, in)
	if err != nil {
		t.Fatal(err)
	}
	if first.CandidateID != "a" {
		t.Fatalf("first live pick = %q, want a", first.CandidateID)
	}
	if i.inflight["a"] != 1 {
		t.Fatalf("live pick must record in-flight: %#v", i.inflight)
	}

	for _, mode := range []plugin.CallMode{plugin.CallModeExplain, plugin.CallModeShadow} {
		ctx := plugin.WithCall(context.Background(), plugin.CallContext{
			RequestID: "diagnostic", Mode: mode,
		})
		for n := 0; n < 100; n++ {
			res, err := i.Pick(ctx, in)
			if err != nil {
				t.Fatalf("mode %s iteration %d: %v", mode, n, err)
			}
			if res.CandidateID != "a" {
				t.Fatalf("mode %s iteration %d picked %q, want a", mode, n, res.CandidateID)
			}
			if len(i.inflight) != 1 || i.inflight["a"] != 1 {
				t.Fatalf("mode %s changed in-flight state: %#v", mode, i.inflight)
			}
		}
	}

	// The live penalty must still work after diagnostics ran.
	second, err := i.Pick(liveCtx, in)
	if err != nil {
		t.Fatal(err)
	}
	if second.CandidateID != "b" {
		t.Fatalf("live pick after diagnostics = %q, want b (a penalized)", second.CandidateID)
	}
	i.ReleaseInflight("a")
	third, err := i.Pick(liveCtx, in)
	if err != nil {
		t.Fatal(err)
	}
	if third.CandidateID != "a" {
		t.Fatalf("live pick after release = %q, want a", third.CandidateID)
	}
}
