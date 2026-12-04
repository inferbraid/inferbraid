package perf_test

import (
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/discovery"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/tests/perf"
)

// TestRenewalLeadCoversTailRetryMargin measures renew scheduling under a
// virtual clock and asserts RefreshAhead covers renew-tail P99 + switch retry + margin.
func TestRenewalLeadCoversTailRetryMargin(t *testing.T) {
	agg := sharedAggregator(t)

	clock := testutil.NewVirtualClock(time.Unix(10_000, 0))
	view := discovery.NewView(clock, time.Minute)
	view.BeginSession("perf-session")

	switchRetry := 200 * time.Millisecond
	margin := 100 * time.Millisecond
	configuredAhead := 500 * time.Millisecond

	planner := discovery.NewRenewalPlanner(view, clock, discovery.RenewalConfig{
		MaxBatch: 1, MinRetry: 50 * time.Millisecond, MaxRetry: switchRetry,
		RefreshAhead: configuredAhead, MaxJitter: 0,
	})
	scope := syncv1.StreamScope{
		Kind: syncv1.StreamEndpoints, ReleaseGroup: perfGroup,
		PoolUID: "pool-a", BindingID: "binding-perf",
	}
	planner.SetNeeded(scope, discovery.NeedActive, true)

	// Drive several renew cycles; inject bounded failures then success to
	// sample "renew tail" as time from due→Succeeded under retry pressure.
	tails := make([]time.Duration, 0, 12)
	for range 12 {
		batch := planner.Due()
		if len(batch) != 1 {
			// Advance until due.
			clock.Advance(10 * time.Millisecond)
			batch = planner.Due()
		}
		if len(batch) != 1 {
			t.Fatalf("expected one refresh, got %d", len(batch))
		}
		started := clock.Now()
		// One failure (retry) then success — models switch/retry tail.
		planner.Failed(batch[0].RefreshID)
		clock.Advance(planner.RetryDelay(scope))
		retryBatch := planner.Due()
		if len(retryBatch) != 1 {
			t.Fatalf("expected retry refresh, got %d", len(retryBatch))
		}
		// Simulate renew RPC latency (tail contribution).
		renewRPC := 25 * time.Millisecond
		clock.Advance(renewRPC)
		planner.Succeeded(retryBatch[0].RefreshID)
		tails = append(tails, clock.Now().Sub(started))
	}

	samples := make([]perf.LatencySample, len(tails))
	for i, d := range tails {
		samples[i] = perf.LatencySample{FirstByte: d, Total: d}
	}
	stats := perf.Summarize(samples, 1)
	required := stats.LatencyP99 + switchRetry + margin
	covers := configuredAhead >= required

	row := perf.RenewalLeadRow{
		RenewTailP99:    stats.LatencyP99.String(),
		SwitchRetry:     switchRetry.String(),
		Margin:          margin.String(),
		RequiredAhead:   required.String(),
		ConfiguredAhead: configuredAhead.String(),
		Covers:          covers,
		Notes: "Virtual-clock discovery.RenewalPlanner measurement. " +
			"SLO declaration requires RefreshAhead >= renew-tail P99 + switch retry + margin.",
	}
	agg.SetRenewal(row)
	if !covers {
		t.Fatalf("RefreshAhead %s does not cover required budget %s (tail P99=%s)",
			configuredAhead, required, stats.LatencyP99)
	}
}
