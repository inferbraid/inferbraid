package full_test

import (
	"strconv"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/weighted"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// TestPolicyBaseline compares offline decisions on identical synthetic hints.
// It measures tradeoffs, not actual vendor prices, throughput or response times.
func TestPolicyBaseline(t *testing.T) {
	inst, err := weighted.Factory{}.Create(t.Context(), []byte(`{"weights":{"a":1,"b":1,"c":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	selector := inst.(plugin.L1Selector)
	type hints struct{ cost, latency, capacity int }
	input := plugin.L1DecisionInput{Candidates: []plugin.Candidate{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
	const requests = 3000
	for _, policy := range []string{"weighted", "cost", "latency", "capacity"} {
		totals := hints{}
		fallback := 0
		for n := range requests {
			ctx := plugin.WithCall(t.Context(), plugin.CallContext{RequestID: strconv.Itoa(n)})
			base, err := selector.Select(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			view := map[string]hints{"a": {1, 80, 20}, "b": {3, 20, 30}, "c": {2, 50, 90}}
			selected := base.CandidateID
			if policy != "weighted" && n%10 == 0 {
				// Simulate an incomplete view for ten percent of requests.
				fallback++
			} else {
				for _, candidate := range input.Candidates {
					a, b := view[candidate.ID], view[selected]
					if (policy == "cost" && a.cost < b.cost) || (policy == "latency" && a.latency < b.latency) || (policy == "capacity" && a.capacity > b.capacity) {
						selected = candidate.ID
					}
				}
			}
			h := view[selected]
			totals.cost += h.cost
			totals.latency += h.latency
			totals.capacity += h.capacity
		}
		if (policy == "cost" && totals.cost > requests*12/10) || (policy == "latency" && totals.latency > requests*26) || (policy == "capacity" && totals.capacity < requests*83) {
			t.Fatal(policy, totals)
		}
		t.Logf("%s n=%d fallback=%d mean cost=%.2f latency=%.2f capacity=%.2f", policy, requests, fallback, float64(totals.cost)/requests, float64(totals.latency)/requests, float64(totals.capacity)/requests)
	}
}
