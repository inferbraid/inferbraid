package pick_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/pick"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestRepeatedSelectionDeterministicHighest(t *testing.T) {
	t.Parallel()
	inst, err := pick.Factory{}.Create(context.Background(), []byte(`{
		"mode":"highest",
		"scores":{"a":0.9,"b":0.9,"c":0.2}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	picker := inst.(plugin.L2Picker)
	ctx := plugin.WithCall(context.Background(), plugin.CallContext{RequestID: "req-1"})
	in := plugin.L2DecisionInput{Candidates: []plugin.Candidate{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
	first, err := picker.Pick(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	// Reset local inflight so penalty does not change deterministic tie-break tests.
	if rel, ok := inst.(interface{ ReleaseInflight(string) }); ok {
		rel.ReleaseInflight(first.CandidateID)
	}
	second, err := picker.Pick(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if first.CandidateID != second.CandidateID {
		t.Fatalf("deterministic pick must be stable: %s vs %s", first.CandidateID, second.CandidateID)
	}
	if first.CandidateID != "a" && first.CandidateID != "b" {
		t.Fatalf("expected highest-score candidate, got %s", first.CandidateID)
	}
}

func TestOutOfRangeScoresRejected(t *testing.T) {
	t.Parallel()
	if _, err := (pick.Factory{}).Create(context.Background(), []byte(`{
		"mode":"highest","scores":{"a":1.5}
	}`)); err == nil {
		t.Fatal("expected out-of-range config rejection")
	}

	inst, err := pick.Factory{}.Create(context.Background(), []byte(`{"mode":"highest"}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = inst.(plugin.L2Picker).Pick(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{{ID: "a", Attrs: map[string]string{"score": "2"}}},
	})
	if err == nil {
		t.Fatal("expected out-of-range score error")
	}
}

func TestMissingScoreNotTreatedAsZero(t *testing.T) {
	t.Parallel()
	inst, err := pick.Factory{}.Create(context.Background(), []byte(`{
		"mode":"highest","scores":{"a":0.1}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.L2Picker).Pick(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{{ID: "a"}, {ID: "b"}}, // b missing
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.CandidateID != "a" {
		t.Fatalf("missing score must not compete as zero, got %s", res.CandidateID)
	}
}

func TestPickReadsHostAggregatedScores(t *testing.T) {
	t.Parallel()
	inst, err := pick.Factory{}.Create(context.Background(), []byte(`{"mode":"highest"}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.L2Picker).Pick(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{{ID: "a"}, {ID: "b"}},
		AggregatedScores: []plugin.CandidateScore{
			{CandidateID: "a", Score: 0.2},
			{CandidateID: "b", Score: 0.95},
		},
	})
	if err != nil {
		t.Fatalf("Pick with AggregatedScores failed: %v", err)
	}
	if res.CandidateID != "b" {
		t.Fatalf("picked %q, want b", res.CandidateID)
	}
}
