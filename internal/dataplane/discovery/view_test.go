package discovery_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/discovery"
	"github.com/inferbraid/inferbraid/internal/testutil"
)

func TestIndependentCursorsIgnoreDuplicatesAndResyncOnlyGapPartition(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(1_000, 0))
	view := discovery.NewView(clock, time.Minute)
	view.BeginSession("session-1")

	config := syncv1.StreamScope{Kind: syncv1.StreamConfig, ReleaseGroup: "group-a"}
	endpoints := syncv1.StreamScope{
		Kind: syncv1.StreamEndpoints, ReleaseGroup: "group-a",
		PoolUID: "pool-1", BindingID: "binding-1",
	}
	if _, err := view.ApplySnapshot(snapshot(config, "cfg-base", "1", []byte("config"))); err != nil {
		t.Fatal(err)
	}
	empty := snapshot(endpoints, "ep-base", "4", []byte{})
	if _, err := view.ApplySnapshot(empty); err != nil {
		t.Fatal(err)
	}
	if _, err := view.ApplySnapshot(empty); err != nil {
		t.Fatalf("duplicate snapshot: %v", err)
	}

	state, known := view.Partition(endpoints)
	if !known || state.Payload == nil || len(state.Payload) != 0 {
		t.Fatalf("known empty inventory lost: known=%v state=%#v", known, state)
	}

	resync, err := view.ApplyDelta(syncv1.Delta{
		Scope: endpoints, Baseline: "ep-base", PreviousVersion: "2",
		Version: "5", Payload: []byte("late"), Digest: discovery.Digest([]byte("late")),
		SessionGeneration: "session-1",
	})
	if !errors.Is(err, discovery.ErrGap) {
		t.Fatalf("gap error = %v", err)
	}
	if resync == nil || resync.Scope != endpoints {
		t.Fatalf("resync = %#v", resync)
	}
	configState, ok := view.Partition(config)
	if !ok || configState.Version != "1" || string(configState.Payload) != "config" {
		t.Fatalf("unrelated config partition changed: %#v, %v", configState, ok)
	}
}

func TestRefreshUsesLocalAnchorAndRejectsLateOrOldSessionResult(t *testing.T) {
	start := time.Unix(2_000, 0)
	clock := testutil.NewVirtualClock(start)
	view := discovery.NewView(clock, 30*time.Second)
	view.BeginSession("session-1")
	scope := syncv1.StreamScope{
		Kind: syncv1.StreamEndpoints, ReleaseGroup: "group-a",
		PoolUID: "pool-1", BindingID: "binding-1",
	}
	payload := []byte(`{"endpoints":[]}`)
	if _, err := view.ApplySnapshot(snapshot(scope, "base", "7", payload)); err != nil {
		t.Fatal(err)
	}

	refresh, err := view.BeginRefresh(scope, "refresh-1")
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(10 * time.Second)
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		RefreshID: refresh.RefreshID, Scope: scope, Version: "7",
		Digest: discovery.Digest(payload), SessionGeneration: "session-1",
	}); err != nil {
		t.Fatal(err)
	}
	if got, want := view.ValidUntil(scope), start.Add(30*time.Second); !got.Equal(want) {
		t.Fatalf("valid until = %v, want %v", got, want)
	}

	old, err := view.BeginRefresh(scope, "refresh-old-session")
	if err != nil {
		t.Fatal(err)
	}
	view.BeginSession("session-2")
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		RefreshID: old.RefreshID, Scope: scope, Version: "7",
		Digest: discovery.Digest(payload), SessionGeneration: "session-1",
	}); !errors.Is(err, discovery.ErrStaleSession) {
		t.Fatalf("old session refresh = %v", err)
	}

	current, err := view.BeginRefresh(scope, "refresh-late")
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(31 * time.Second)
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		RefreshID: current.RefreshID, Scope: scope, Version: "7",
		Digest: discovery.Digest(payload), SessionGeneration: "session-2",
	}); !errors.Is(err, discovery.ErrStaleRefresh) {
		t.Fatalf("expired local refresh = %v", err)
	}
	if view.Fresh(scope) {
		t.Fatal("late refresh extended validity from receipt time")
	}
}

func TestLateRefreshDigestCannotReplaceNewerPush(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(2_500, 0))
	view := discovery.NewView(clock, time.Minute)
	view.BeginSession("session-1")
	scope := syncv1.StreamScope{
		Kind: syncv1.StreamEndpoints, ReleaseGroup: "group-a",
		PoolUID: "pool-1", BindingID: "binding-1",
	}
	oldPayload := []byte(`{"endpoints":[{"id":"old"}]}`)
	if _, err := view.ApplySnapshot(snapshot(scope, "base-1", "1", oldPayload)); err != nil {
		t.Fatal(err)
	}
	refresh, err := view.BeginRefresh(scope, "refresh-old")
	if err != nil {
		t.Fatal(err)
	}
	newPayload := []byte(`{"endpoints":[{"id":"new"}]}`)
	if _, err := view.ApplySnapshot(snapshot(scope, "base-2", "2", newPayload)); err != nil {
		t.Fatal(err)
	}
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		RefreshID: refresh.RefreshID, Scope: scope, Version: "1",
		Digest: discovery.Digest(oldPayload), Snapshot: oldPayload,
		SessionGeneration: "session-1",
	}); !errors.Is(err, discovery.ErrStaleRefresh) {
		t.Fatalf("late digest = %v", err)
	}
	state, ok := view.Partition(scope)
	if !ok || state.Version != "2" || !bytes.Equal(state.Payload, newPayload) {
		t.Fatalf("late digest replaced current view: %#v", state)
	}
	if !view.ValidUntil(scope).IsZero() {
		t.Fatal("late digest extended freshness")
	}
}

func TestOrdinaryPushDoesNotExtendAndExpiryBlocksOnlyNewAttempts(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(3_000, 0))
	view := discovery.NewView(clock, 10*time.Second)
	view.BeginSession("session-1")
	scope := syncv1.StreamScope{
		Kind: syncv1.StreamEndpoints, ReleaseGroup: "group-a",
		PoolUID: "pool-1", BindingID: "binding-1",
	}
	initial := []byte(`{"endpoints":[{"id":"ep-1","generation":"g1","address":"http://127.0.0.1"}]}`)
	if _, err := view.ApplySnapshot(snapshot(scope, "base", "1", initial)); err != nil {
		t.Fatal(err)
	}
	refresh, _ := view.BeginRefresh(scope, "refresh-1")
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		RefreshID: refresh.RefreshID, Scope: scope, Version: "1",
		Digest: discovery.Digest(initial), SessionGeneration: "session-1",
	}); err != nil {
		t.Fatal(err)
	}
	validUntil := view.ValidUntil(scope)

	empty := []byte(`{"endpoints":[]}`)
	if _, err := view.ApplySnapshot(snapshot(scope, "base-2", "2", empty)); err != nil {
		t.Fatal(err)
	}
	if !view.ValidUntil(scope).Equal(validUntil) {
		t.Fatal("ordinary push extended validity")
	}
	clock.Advance(11 * time.Second)
	healthCalls := 0
	if _, err := view.ForNewAttempt(scope, discovery.Strict, func(discovery.Endpoint) bool {
		healthCalls++
		return true
	}); !errors.Is(err, discovery.ErrExpired) {
		t.Fatalf("strict attempt after expiry = %v", err)
	}
	if healthCalls != 0 {
		t.Fatalf("expired view evaluated %d targets for a new dial", healthCalls)
	}

	established, cancel := view.TrackEstablished()
	defer cancel()
	select {
	case <-established.Done():
		t.Fatal("discovery expiry canceled established stream")
	default:
	}
}

func TestMissingAndEmptyLocalViewsHaveDistinctNoTargetFailures(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(3_500, 0))
	view := discovery.NewView(clock, time.Minute)
	view.BeginSession("session-1")
	scope := syncv1.StreamScope{
		Kind: syncv1.StreamEndpoints, ReleaseGroup: "group-a",
		PoolUID: "pool-1", BindingID: "binding-1",
	}
	if _, err := view.ForNewAttempt(scope, discovery.Strict, nil); !errors.Is(err, discovery.ErrUnknown) {
		t.Fatalf("missing view = %v", err)
	}
	empty := []byte(`{"endpoints":[]}`)
	if _, err := view.ApplySnapshot(snapshot(scope, "base", "1", empty)); err != nil {
		t.Fatal(err)
	}
	refresh, _ := view.BeginRefresh(scope, "refresh-empty")
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		RefreshID: refresh.RefreshID, Scope: scope, Version: "1",
		Digest: discovery.Digest(empty), SessionGeneration: "session-1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := view.ForNewAttempt(scope, discovery.Strict, nil); !errors.Is(err, discovery.ErrNoEligibleTarget) {
		t.Fatalf("known empty view = %v", err)
	}
}

func TestLastInventoryStillRequiresLocalHealthAndIsNotBoundedDrain(t *testing.T) {
	clock := testutil.NewVirtualClock(time.Unix(4_000, 0))
	view := discovery.NewView(clock, time.Second)
	view.BeginSession("session-1")
	scope := syncv1.StreamScope{
		Kind: syncv1.StreamEndpoints, ReleaseGroup: "group-a",
		PoolUID: "pool-1", BindingID: "binding-1",
	}
	payload := []byte(`{"endpoints":[` +
		`{"id":"healthy","generation":"g1","address":"http://127.0.0.1"},` +
		`{"id":"unhealthy","generation":"g1","address":"http://127.0.0.2"}]}`)
	if _, err := view.ApplySnapshot(snapshot(scope, "base", "1", payload)); err != nil {
		t.Fatal(err)
	}
	refresh, _ := view.BeginRefresh(scope, "refresh-1")
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		RefreshID: refresh.RefreshID, Scope: scope, Version: "1",
		Digest: discovery.Digest(payload), SessionGeneration: "session-1",
	}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Second)

	result, err := view.ForNewAttempt(scope, discovery.LastInventory, func(endpoint discovery.Endpoint) bool {
		return endpoint.ID == "healthy"
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.BoundedDrain || len(result.Endpoints) != 1 || result.Endpoints[0].ID != "healthy" {
		t.Fatalf("last inventory result = %#v", result)
	}
}

func snapshot(scope syncv1.StreamScope, baseline, version string, payload []byte) syncv1.Snapshot {
	return syncv1.Snapshot{
		Scope: scope, Baseline: baseline, Version: version,
		Digest: discovery.Digest(payload), Payload: payload,
		SessionGeneration: "session-1",
	}
}
