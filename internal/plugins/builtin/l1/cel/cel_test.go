package cel_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/cel"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestCELFilterAndMatch(t *testing.T) {
	t.Parallel()
	filterInst, err := cel.Factory{}.Create(context.Background(), []byte(`{
		"stage":"Filter",
		"expression":"hasAttr(attrs, \"tier\") && attrs[\"tier\"] == \"gold\""
	}`))
	if err != nil {
		t.Fatal(err)
	}
	kept, err := filterInst.(plugin.L1Filterer).Filter(context.Background(), plugin.L1DecisionInput{
		Attrs:      meta.Attrs{"tier": "gold"},
		Candidates: []plugin.Candidate{{ID: "a"}, {ID: "b"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(kept.CandidateIDs) != 2 {
		t.Fatalf("got %#v", kept.CandidateIDs)
	}

	matchInst, err := cel.Factory{}.Create(context.Background(), []byte(`{
		"stage":"Match",
		"expression":"candidate_ids.filter(id, id == \"pool-a\")"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	pref, err := matchInst.(plugin.L1Matcher).Match(context.Background(), plugin.L1DecisionInput{
		Candidates: []plugin.Candidate{{ID: "pool-a"}, {ID: "pool-b"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pref.PreferredIDs) != 1 || pref.PreferredIDs[0] != "pool-a" {
		t.Fatalf("got %#v", pref.PreferredIDs)
	}
}
