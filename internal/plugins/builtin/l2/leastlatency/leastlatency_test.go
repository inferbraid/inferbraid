package leastlatency_test

import (
	"context"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/leastlatency"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

func TestExpiredLatencyOmitted(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	store := signals.NewStore(fixedClock{t: now})
	store.Upsert([]plugin.Signal{
		{
			EndpointID: "fast", Generation: "g", Name: leastlatency.DefaultSignalName,
			Value: 100, Source: "fixture", SampledAt: now, ExpiresAt: now.Add(time.Minute),
		},
		{
			EndpointID: "stale", Generation: "g", Name: leastlatency.DefaultSignalName,
			Value: 10, Source: "fixture", SampledAt: now.Add(-time.Minute), ExpiresAt: now,
		},
	}, true)
	inst, err := (leastlatency.Factory{Signals: store}).Create(context.Background(), []byte(`{"maxLatencyMs":1000}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{
			{ID: "fast", Generation: "g"},
			{ID: "stale", Generation: "g"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Scores) != 1 || res.Scores[0].CandidateID != "fast" {
		t.Fatalf("expired sample must be omitted, got %#v", res.Scores)
	}
}
