package sessionsticky_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/sessionsticky"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestSessionStickyIsPreferenceOnly(t *testing.T) {
	t.Parallel()
	inst, err := sessionsticky.Factory{}.Create(context.Background(), []byte(`{
		"sessionHeader":"x-session-id","hitScore":1,"missScore":0
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{
		Meta: meta.RequestMeta{Extensions: map[string]any{
			"headers": map[string]string{"x-session-id": "sess-1"},
		}},
		Candidates: []plugin.Candidate{{ID: "e1"}, {ID: "e2"}, {ID: "e3"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	hits := 0
	for _, s := range res.Scores {
		if s.Score == 1 {
			hits++
		}
	}
	if hits != 1 {
		t.Fatalf("expected exactly one sticky hit, got %#v", res.Scores)
	}
}
