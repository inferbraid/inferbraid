package leastrequest_test

import (
	"context"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/leastrequest"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }

func TestScoreOmitsMissingAndRejectsOutOfRange(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	store := signals.NewStore(fixedClock{t: now})
	store.Upsert([]plugin.Signal{{
		EndpointID: "e1", Generation: "g", Name: signals.SignalLoadWaitingRequests,
		Value: 2, Source: signals.SourceVLLMProm,
		SampledAt: now, ExpiresAt: now.Add(time.Minute),
	}}, true)

	inst, err := (leastrequest.Factory{Signals: store}).Create(context.Background(), []byte(`{
		"mode":"score","maxWaitingRequests":10,"maxRunningRequests":0,"missingPolicy":"omit"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{
			{ID: "e1", Generation: "g"},
			{ID: "e2", Generation: "g"}, // missing -> omit, not zero
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Scores) != 1 || res.Scores[0].CandidateID != "e1" {
		t.Fatalf("missing must be omitted, got %#v", res.Scores)
	}
	if res.Scores[0].Score <= 0 || res.Scores[0].Score > 1 {
		t.Fatalf("score out of range: %v", res.Scores[0].Score)
	}
}

func TestFilterCapabilityDegradeKeepsHardSet(t *testing.T) {
	t.Parallel()
	inst, err := leastrequest.Factory{}.Create(context.Background(), []byte(`{
		"mode":"filter","maxWaitingRequests":5
	}`))
	if err != nil {
		t.Fatal(err)
	}
	// Only candidates provided by the host may be returned; no widening.
	res, err := inst.(plugin.L2Filterer).Filter(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{
			{ID: "e1", Attrs: map[string]string{"waiting_requests": "1"}},
			{ID: "e2", Attrs: map[string]string{"waiting_requests": "9"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.CandidateIDs) != 1 || res.CandidateIDs[0] != "e1" {
		t.Fatalf("got %#v", res.CandidateIDs)
	}
	for _, id := range res.CandidateIDs {
		if id == "e3" {
			t.Fatal("filter must not invent candidates")
		}
	}
}
