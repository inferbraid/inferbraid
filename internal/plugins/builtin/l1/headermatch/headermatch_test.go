package headermatch_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/headermatch"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestMatchUsesTrustedAttrsNotHeaders(t *testing.T) {
	t.Parallel()
	inst, err := headermatch.Factory{}.Create(context.Background(), []byte(`{
		"rules":[
			{"source":"attr","name":"tier","exact":"gold","target":"pool-gold"},
			{"source":"header","name":"x-test-user","exact":"alice","target":"pool-canary"}
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	matcher := inst.(plugin.L1Matcher)

	// Trusted attr match.
	res, err := matcher.Match(context.Background(), plugin.L1DecisionInput{
		Attrs: meta.Attrs{"tier": "gold"},
		Candidates: []plugin.Candidate{
			{ID: "pool-gold"}, {ID: "pool-canary"}, {ID: "pool-other"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.PreferredIDs) != 1 || res.PreferredIDs[0] != "pool-gold" {
		t.Fatalf("got %#v", res.PreferredIDs)
	}

	// Header value must not satisfy an attr rule.
	res, err = matcher.Match(context.Background(), plugin.L1DecisionInput{
		Meta: meta.RequestMeta{Extensions: map[string]any{
			"headers": map[string]string{"tier": "gold"},
		}},
		Candidates: []plugin.Candidate{{ID: "pool-gold"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.PreferredIDs) != 0 {
		t.Fatalf("header must not satisfy attr rule, got %#v", res.PreferredIDs)
	}

	// Ordinary header rule.
	res, err = matcher.Match(context.Background(), plugin.L1DecisionInput{
		Meta: meta.RequestMeta{Extensions: map[string]any{
			"headers": map[string]string{"x-test-user": "alice"},
		}},
		Candidates: []plugin.Candidate{{ID: "pool-canary"}, {ID: "pool-gold"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.PreferredIDs) != 1 || res.PreferredIDs[0] != "pool-canary" {
		t.Fatalf("got %#v", res.PreferredIDs)
	}

	// Preference outside candidate set is dropped (hard constraints win).
	res, err = matcher.Match(context.Background(), plugin.L1DecisionInput{
		Attrs:      meta.Attrs{"tier": "gold"},
		Candidates: []plugin.Candidate{{ID: "pool-other"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.PreferredIDs) != 0 {
		t.Fatalf("expected empty preferences, got %#v", res.PreferredIDs)
	}
}
