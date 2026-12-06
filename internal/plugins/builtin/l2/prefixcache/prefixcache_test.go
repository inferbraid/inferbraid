package prefixcache_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/prefixcache"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestPrefixCacheDomainIsolation(t *testing.T) {
	t.Parallel()
	inst, err := prefixcache.Factory{}.Create(context.Background(), []byte(`{
		"modelVersion":"m1","cacheDomain":"dom-a"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{
			{ID: "e1", Attrs: map[string]string{"model_version": "m1", "cache_domain": "dom-a", "prefix_approx_hit": "0.8"}},
			{ID: "e2", Attrs: map[string]string{"model_version": "m1", "cache_domain": "dom-b", "prefix_approx_hit": "0.9"}},
			{ID: "e3", Attrs: map[string]string{"model_version": "m2", "cache_domain": "dom-a", "prefix_approx_hit": "1.0"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Scores) != 1 || res.Scores[0].CandidateID != "e1" || res.Scores[0].Score != 0.8 {
		t.Fatalf("got %#v", res.Scores)
	}
}
