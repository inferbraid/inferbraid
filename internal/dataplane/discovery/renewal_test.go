package discovery_test

import (
	"errors"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/discovery"
	"github.com/inferbraid/inferbraid/internal/testutil"
)

func TestRenewalPlannerOnlyRenewsNeededPartitionsWithBoundedBatchAndRetry(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(5_000, 0))
	view := discovery.NewView(clock, time.Minute)
	view.BeginSession("session-1")
	planner := discovery.NewRenewalPlanner(view, clock, discovery.RenewalConfig{
		MaxBatch: 2, MinRetry: time.Second, MaxRetry: 4 * time.Second,
		RefreshAhead: 10 * time.Second, MaxJitter: 2 * time.Second,
	})
	scopes := []syncv1.StreamScope{
		{Kind: syncv1.StreamConfig, ReleaseGroup: "group-a"},
		{Kind: syncv1.StreamRevocations, ReleaseGroup: "group-a"},
		{
			Kind: syncv1.StreamEndpoints, ReleaseGroup: "group-a",
			PoolUID: "pool-1", BindingID: "binding-1",
		},
	}
	planner.SetNeeded(scopes[0], discovery.NeedActive, true)
	planner.SetNeeded(scopes[1], discovery.NeedWarmup, true)
	planner.SetNeeded(scopes[2], discovery.NeedUndrained, true)
	unneeded := syncv1.StreamScope{Kind: syncv1.StreamConfig, ReleaseGroup: "group-b"}

	batch := planner.Due()
	if len(batch) != 2 {
		t.Fatalf("batch size = %d, want 2", len(batch))
	}
	for _, refresh := range batch {
		if refresh.Scope == unneeded {
			t.Fatal("renewed an unneeded partition")
		}
		planner.Failed(refresh.RefreshID)
	}
	if got := planner.Due(); len(got) != 1 {
		t.Fatalf("immediate retry batch size = %d, want remaining partition only", len(got))
	} else {
		planner.Failed(got[0].RefreshID)
	}
	if got := planner.Due(); len(got) != 0 {
		t.Fatalf("retried without backoff: %#v", got)
	}

	clock.Advance(time.Second)
	if got := planner.Due(); len(got) != 2 {
		t.Fatalf("retry batch size = %d, want bounded 2", len(got))
	}
	clock.Advance(10 * time.Second)
	for range 4 {
		batch = planner.Due()
		for _, refresh := range batch {
			planner.Failed(refresh.RefreshID)
		}
		clock.Advance(4 * time.Second)
	}
	if delay := planner.RetryDelay(scopes[0]); delay > 4*time.Second {
		t.Fatalf("retry delay = %v, exceeds cap", delay)
	}
}

func TestRenewalPlannerStopsWhenPartitionNoLongerNeeded(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(6_000, 0))
	view := discovery.NewView(clock, time.Minute)
	view.BeginSession("session-1")
	planner := discovery.NewRenewalPlanner(view, clock, discovery.RenewalConfig{MaxBatch: 1})
	scope := syncv1.StreamScope{Kind: syncv1.StreamConfig, ReleaseGroup: "group-a"}
	planner.SetNeeded(scope, discovery.NeedWarmup, true)
	planner.SetNeeded(scope, discovery.NeedActive, true)
	planner.SetNeeded(scope, discovery.NeedWarmup, false)
	if got := planner.Due(); len(got) != 1 {
		t.Fatalf("active partition was not renewed: %#v", got)
	}
	planner.SetNeeded(scope, discovery.NeedActive, false)
	planner.Failed(planner.Pending(scope))
	clock.Advance(time.Hour)
	if got := planner.Due(); len(got) != 0 {
		t.Fatalf("renewed unneeded partition: %#v", got)
	}
}

func TestRenewalPlannerSessionRotationDoesNotWaitForOldRefresh(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(6_500, 0))
	view := discovery.NewView(clock, time.Minute)
	view.BeginSession("session-1")
	planner := discovery.NewRenewalPlanner(view, clock, discovery.RenewalConfig{MaxBatch: 1})
	scope := syncv1.StreamScope{Kind: syncv1.StreamConfig, ReleaseGroup: "group-a"}
	planner.SetNeeded(scope, discovery.NeedActive, true)
	first := planner.Due()
	if len(first) != 1 {
		t.Fatalf("first refreshes = %#v", first)
	}

	view.BeginSession("session-2")
	planner.SessionRotated()
	second := planner.Due()
	if len(second) != 1 || second[0].SessionGeneration != "session-2" ||
		second[0].RefreshID == first[0].RefreshID {
		t.Fatalf("rotated refreshes = %#v", second)
	}
}

func TestRenewalPlannerRetriesAfterMissingResult(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(7_000, 0))
	view := discovery.NewView(clock, time.Minute)
	view.BeginSession("session-1")
	planner := discovery.NewRenewalPlanner(view, clock, discovery.RenewalConfig{
		RequestTimeout: 4 * time.Second, MinRetry: time.Second,
	})
	scope := syncv1.StreamScope{Kind: syncv1.StreamConfig, ReleaseGroup: "group-a"}
	planner.SetNeeded(scope, discovery.NeedActive, true)
	first := planner.Due()
	if len(first) != 1 {
		t.Fatalf("first refreshes = %+v", first)
	}
	clock.Advance(4 * time.Second)
	if got := planner.Due(); len(got) != 0 || planner.Pending(scope) != "" {
		t.Fatalf("timeout must clear the request and enter backoff: %+v", got)
	}
	payload := []byte(`{}`)
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		RefreshID: first[0].RefreshID, Scope: scope, Version: "1",
		Digest: discovery.Digest(payload), Snapshot: payload, SessionGeneration: "session-1",
	}); !errors.Is(err, discovery.ErrStaleSession) {
		t.Fatalf("result for abandoned refresh = %v", err)
	}
	clock.Advance(time.Second)
	if got := planner.Due(); len(got) != 1 || got[0].RefreshID == first[0].RefreshID {
		t.Fatalf("retry refreshes = %+v", got)
	}
}
