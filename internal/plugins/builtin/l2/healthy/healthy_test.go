package healthy_test

import (
	"context"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/healthy"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

func TestFilterDropsUnhealthy(t *testing.T) {
	t.Parallel()
	inst, err := healthy.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.L2Filterer).Filter(context.Background(), plugin.L2DecisionInput{
		PoolID: "p1",
		Candidates: []plugin.Candidate{
			{ID: "e1", Attrs: map[string]string{"healthy": "true"}},
			{ID: "e2", Attrs: map[string]string{"healthy": "false"}},
			{ID: "e3"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.CandidateIDs) != 2 || res.CandidateIDs[0] != "e1" || res.CandidateIDs[1] != "e3" {
		t.Fatalf("unexpected filter result: %#v", res.CandidateIDs)
	}
}

func TestFilterUsesFreshSignalsAndIgnoresExpired(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	store := signals.NewStore(fixedClock{t: now})
	store.Upsert([]plugin.Signal{
		{
			EndpointID: "e1", Generation: "g1", Name: signals.SignalHealthPassiveBreak,
			Value: 1, Source: signals.SourceHealthPassiveBreak,
			SampledAt: now.Add(-time.Second), ExpiresAt: now.Add(time.Minute),
		},
		{
			EndpointID: "e2", Generation: "g1", Name: signals.SignalHealthPassiveBreak,
			Value: 1, Source: signals.SourceHealthPassiveBreak,
			SampledAt: now.Add(-time.Minute), ExpiresAt: now, // expired (exclusive)
		},
	}, true)

	inst, err := (healthy.Factory{Signals: store}).Create(context.Background(), []byte(`{
		"rejectPassiveBreak":true,"requireModelReady":false
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.L2Filterer).Filter(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{
			{ID: "e1", Generation: "g1"},
			{ID: "e2", Generation: "g1"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.CandidateIDs) != 1 || res.CandidateIDs[0] != "e2" {
		t.Fatalf("expired passive break must not drop e2, got %#v", res.CandidateIDs)
	}
}
