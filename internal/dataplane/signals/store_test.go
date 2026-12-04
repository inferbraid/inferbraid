package signals_test

import (
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestLateSampleNotMarkedFreshByArrival(t *testing.T) {
	t.Parallel()

	start := time.Unix(10_000, 0).UTC()
	clock := testutil.NewVirtualClock(start)
	store := signals.NewStore(clock)

	sampled := start.Add(-30 * time.Second)
	expires := start.Add(-5 * time.Second) // already expired before "now"
	store.Upsert([]plugin.Signal{{
		EndpointID:      "ep-1",
		Generation:      "g1",
		Name:            "inferbraid.load.running_requests",
		Value:           3,
		Source:          "vllm.prom.v1",
		SemanticVersion: "1",
		SampledAt:       sampled,
		ExpiresAt:       expires,
	}}, true)

	if _, ok := store.Fresh("ep-1", "g1", "inferbraid.load.running_requests", "vllm.prom.v1"); ok {
		t.Fatal("expired sample must not be fresh even if just arrived")
	}
	if view := store.View("ep-1", "g1", ""); len(view) != 0 {
		t.Fatalf("view should omit late sample, got %#v", view)
	}
	_, rejected := store.Stats()
	if rejected != 1 {
		t.Fatalf("rejectedLate=%d want 1", rejected)
	}
}

func TestFreshnessUsesSampleExpiryNotArrival(t *testing.T) {
	t.Parallel()

	start := time.Unix(20_000, 0).UTC()
	clock := testutil.NewVirtualClock(start)
	store := signals.NewStore(clock)

	sig := plugin.Signal{
		EndpointID:      "ep-2",
		Generation:      "g2",
		Name:            "inferbraid.health.model_ready",
		Value:           1,
		Source:          "health.model_ready.v1",
		SemanticVersion: "1",
		SampledAt:       start,
		ExpiresAt:       start.Add(10 * time.Second),
	}
	store.Upsert([]plugin.Signal{sig}, false)

	if _, ok := store.Fresh("ep-2", "g2", "inferbraid.health.model_ready", "health.model_ready.v1"); !ok {
		t.Fatal("expected fresh signal")
	}

	clock.Advance(11 * time.Second)
	if _, ok := store.Fresh("ep-2", "g2", "inferbraid.health.model_ready", "health.model_ready.v1"); ok {
		t.Fatal("signal must expire by SampledAt/ExpiresAt, not stay fresh from arrival")
	}
}

func TestGenerationMismatchRejectsSignal(t *testing.T) {
	t.Parallel()

	clock := testutil.NewVirtualClock(time.Unix(30_000, 0).UTC())
	store := signals.NewStore(clock)
	now := clock.Now()
	store.Upsert([]plugin.Signal{{
		EndpointID: "ep", Generation: "gen-a", Name: "inferbraid.load.waiting_requests",
		Value: 1, Source: "sglang.prom.v1", SemanticVersion: "1",
		SampledAt: now, ExpiresAt: now.Add(time.Minute),
	}}, false)

	if _, ok := store.Fresh("ep", "gen-b", "inferbraid.load.waiting_requests", "sglang.prom.v1"); ok {
		t.Fatal("wrong generation must not match")
	}
}
