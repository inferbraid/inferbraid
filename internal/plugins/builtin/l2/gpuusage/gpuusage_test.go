package gpuusage_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/gpuusage"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestGPUUsageMissingNotZero(t *testing.T) {
	t.Parallel()
	inst, err := gpuusage.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{
			{ID: "e1", Attrs: map[string]string{"gpu_cache_usage": "0.25"}},
			{ID: "e2"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Scores) != 1 || res.Scores[0].CandidateID != "e1" {
		t.Fatalf("got %#v", res.Scores)
	}
	if res.Scores[0].Score != 0.75 {
		t.Fatalf("score=%v", res.Scores[0].Score)
	}
}
