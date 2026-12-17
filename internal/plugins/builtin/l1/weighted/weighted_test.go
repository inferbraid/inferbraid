package weighted_test

import (
	"context"
	"errors"
	"strconv"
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

// TestSelectCumulativeWeightsBeyondUint32 guards the 32-bit truncation that
// made late pools unreachable when the cumulative int32 weight exceeded 2^32.
func TestSelectCumulativeWeightsBeyondUint32(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		config  string
		weights map[string]int64
	}{
		{
			name:    "sum equals 2^32",
			config:  `{"weights":{"a":1431655765,"b":1431655765,"c":1431655766}}`,
			weights: map[string]int64{"a": 1431655765, "b": 1431655765, "c": 1431655766},
		},
		{
			name:    "sum equals 2^32+1",
			config:  `{"weights":{"a":1431655765,"b":1431655765,"c":1431655767}}`,
			weights: map[string]int64{"a": 1431655765, "b": 1431655765, "c": 1431655767},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inst, err := (weighted.Factory{}).Create(context.Background(), []byte(tc.config))
			if err != nil {
				t.Fatal(err)
			}
			sel := inst.(plugin.L1Selector)
			candidates := []plugin.Candidate{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "standby"}}
			seen := map[string]bool{}
			for n := range 300 {
				// Spread the seeds: FNV-1a keeps high bits correlated for
				// near-identical strings, which would skew a sequential sample.
				seed := strconv.Itoa(int(uint32(n) * 2654435761)) //nolint:gosec // bounded loop counter
				ctx := plugin.WithCall(context.Background(), plugin.CallContext{RequestID: seed})
				res, err := sel.Select(ctx, plugin.L1DecisionInput{Candidates: candidates})
				if err != nil {
					t.Fatalf("seed %d: %v", n, err)
				}
				if _, ok := tc.weights[res.CandidateID]; !ok {
					t.Fatalf("seed %d selected unexpected candidate %q", n, res.CandidateID)
				}
				seen[res.CandidateID] = true
			}
			for _, id := range []string{"a", "b", "c"} {
				if !seen[id] {
					t.Fatalf("weighted candidate %q was unreachable: %#v", id, seen)
				}
			}
		})
	}
}

func TestSelectDeterministicWithWideWeights(t *testing.T) {
	t.Parallel()
	inst, err := (weighted.Factory{}).Create(context.Background(), []byte(
		`{"weights":{"a":2000000000,"b":2000000000,"c":300000000}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	sel := inst.(plugin.L1Selector)
	ctx := plugin.WithCall(context.Background(), plugin.CallContext{RequestID: "stable-request"})
	first, err := sel.Select(ctx, plugin.L1DecisionInput{
		Candidates: []plugin.Candidate{{ID: "a"}, {ID: "b"}, {ID: "c"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := sel.Select(ctx, plugin.L1DecisionInput{
		Candidates: []plugin.Candidate{{ID: "a"}, {ID: "b"}, {ID: "c"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.CandidateID != second.CandidateID {
		t.Fatalf("same seed must select the same pool: %q vs %q", first.CandidateID, second.CandidateID)
	}
}
