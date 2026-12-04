package celcarrier

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestTypeCheckRejectsWrongReturn(t *testing.T) {
	t.Parallel()
	_, err := NewFactory(Config{
		Manifest:   Manifest{Name: "f", Version: "v1", Category: string(plugin.CategoryL2)},
		Stage:      plugin.StageScore,
		Expression: `"not-a-double"`,
	})
	if err == nil {
		t.Fatal("expected type check failure")
	}
}

func TestFilterMissingIsNotFalse(t *testing.T) {
	t.Parallel()
	f, err := NewFactory(Config{
		Manifest:   Manifest{Name: "f", Version: "v1", Category: string(plugin.CategoryL1)},
		Stage:      plugin.StageFilter,
		Expression: `hasAttr(attrs, "must") && attrs["must"] == "yes"`,
	})
	if err != nil {
		t.Fatal(err)
	}
	inst, err := f.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	filter := inst.(plugin.L1Filterer)
	// attrs missing "must" -> hasAttr false, expression false (explicit), not error
	out, err := filter.Filter(context.Background(), plugin.L1DecisionInput{
		Attrs:      map[string]string{},
		Candidates: []plugin.Candidate{{ID: "a"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.CandidateIDs) != 0 {
		t.Fatalf("got %v want filtered out", out.CandidateIDs)
	}

	// Expression that errors on missing map key without hasAttr guard.
	f2, err := NewFactory(Config{
		Manifest:   Manifest{Name: "f2", Version: "v1", Category: string(plugin.CategoryL1)},
		Stage:      plugin.StageFilter,
		Expression: `attrs["missing"] == "x"`,
	})
	if err != nil {
		t.Fatal(err)
	}
	inst2, err := f2.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = inst2.(plugin.L1Filterer).Filter(context.Background(), plugin.L1DecisionInput{
		Attrs:      map[string]string{},
		Candidates: []plugin.Candidate{{ID: "a"}},
	})
	if err == nil {
		t.Fatal("missing key must not coerce to false; want evaluation error")
	}
}

func TestScoreWarmupAndRange(t *testing.T) {
	t.Parallel()
	f, err := NewFactory(Config{
		Manifest:   Manifest{Name: "s", Version: "v1", Category: string(plugin.CategoryL2)},
		Stage:      plugin.StageScore,
		Expression: `0.5`,
	})
	if err != nil {
		t.Fatal(err)
	}
	inst, err := f.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := inst.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{
		PoolID:     "p",
		Candidates: []plugin.Candidate{{ID: "a"}, {ID: "b"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Scores) != 2 || out.Scores[0].Score != 0.5 {
		t.Fatalf("unexpected scores: %+v", out.Scores)
	}
}
