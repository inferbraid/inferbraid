package weighted_test

import (
	"context"
	"errors"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/weighted"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestSelectRespectsWeights(t *testing.T) {
	t.Parallel()
	f := weighted.Factory{}
	inst, err := f.Create(context.Background(), []byte(`{"weights":{"a":9,"b":1,"c":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	sel := inst.(plugin.L1Selector)
	ctx := plugin.WithCall(context.Background(), plugin.CallContext{RequestID: "seed-1"})
	res, err := sel.Select(ctx, plugin.L1DecisionInput{
		Candidates: []plugin.Candidate{{ID: "a"}, {ID: "b"}, {ID: "c"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.CandidateID != "a" && res.CandidateID != "b" {
		t.Fatalf("unexpected candidate %q", res.CandidateID)
	}
	if res.CandidateID == "c" {
		t.Fatal("weight 0 candidate must not be selected")
	}
}

func TestSelectNoCapacity(t *testing.T) {
	t.Parallel()
	f := weighted.Factory{}
	inst, err := f.Create(context.Background(), []byte(`{"weights":{"a":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = inst.(plugin.L1Selector).Select(context.Background(), plugin.L1DecisionInput{
		Candidates: []plugin.Candidate{{ID: "a"}},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	var pe *plugin.Error
	if !errors.As(err, &pe) || pe.Kind != plugin.KindNoCapacity {
		t.Fatalf("want KindNoCapacity, got %#v", err)
	}
}

func TestCreateRejectsNegativeWeight(t *testing.T) {
	t.Parallel()

	if _, err := (weighted.Factory{}).Create(context.Background(), []byte(
		`{"weights":{"a":-1}}`,
	)); err == nil {
		t.Fatal("expected negative weight config to fail")
	}
}
