package discovery_test

import (
	"errors"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	ctrldiscovery "github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/dataplane/discovery"
	"github.com/inferbraid/inferbraid/internal/testutil"
)

func TestEndpointViewRejectsMixedOlderAndConflictingUpdates(t *testing.T) {
	t.Parallel()

	const group = "group-a"
	key := ctrldiscovery.BindingKey{Namespace: "default", PoolUID: "pool-1", BindingID: "binding-1"}
	old := ctrldiscovery.Inventory{Version: 9, Endpoints: []ctrldiscovery.Endpoint{{
		ID: "removed", InstanceGeneration: "g1", Address: "http://127.0.0.1:8000",
	}}}
	current := ctrldiscovery.Inventory{Version: 10, Endpoints: []ctrldiscovery.Endpoint{{
		ID: "current", InstanceGeneration: "g2", Address: "http://127.0.0.1:8001",
	}}}
	conflicting := old
	conflicting.Version = current.Version
	now := time.Unix(1_000, 0)
	clock := testutil.NewVirtualClock(now)
	view := discovery.NewView(clock, time.Minute)
	view.BeginSession("session-1")

	push := func(inventory ctrldiscovery.Inventory, session string) syncv1.Snapshot {
		t.Helper()
		msg, err := ctrldiscovery.SnapshotMessage(group, key, session, inventory)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	newPush := push(current, "session-1")
	if _, err := view.ApplySnapshot(push(old, "session-1")); err != nil {
		t.Fatal(err)
	}
	if _, err := view.ApplySnapshot(newPush); err != nil {
		t.Fatal(err)
	}
	scope := newPush.Scope
	refresh := func(id, session string, inventory ctrldiscovery.Inventory) error {
		t.Helper()
		if _, err := view.BeginRefresh(scope, id); err != nil {
			t.Fatal(err)
		}
		service := ctrldiscovery.NewRefreshService(nil, group)
		results, err := service.RefreshResults(key, ctrldiscovery.ObservationAck{
			RoundID: "round-" + id, Inventory: inventory,
			Refreshes: []ctrldiscovery.RefreshRegistration{{RefreshID: id, SessionGeneration: session}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return view.ApplyRefresh(results[0])
	}
	if err := refresh("initial", "session-1", current); err != nil {
		t.Fatal(err)
	}
	deadline := now.Add(time.Minute)
	clock.Advance(time.Second)
	if _, err := view.ApplySnapshot(newPush); err != nil {
		t.Fatalf("duplicate push: %v", err)
	}
	checkCurrent := func() {
		t.Helper()
		p, _ := view.Partition(scope)
		if p.Baseline != newPush.Baseline || p.Version != newPush.Version || p.Digest != newPush.Digest ||
			!p.ValidUntil.Equal(deadline) {
			t.Errorf("inventory or deadline changed: version=%s, digest=%s, until=%v", p.Version, p.Digest, p.ValidUntil)
		}
	}
	checkCurrent()

	for _, tt := range []struct {
		label     string
		inventory ctrldiscovery.Inventory
	}{
		{"older", old},
		{"conflicting", conflicting},
	} {
		msg := push(tt.inventory, "session-1")
		if _, err := view.ApplySnapshot(msg); err == nil {
			t.Errorf("%s push accepted", tt.label)
		}
		checkCurrent()
	}

	view.BeginSession("session-2")
	for _, tt := range []struct {
		label     string
		inventory ctrldiscovery.Inventory
	}{
		{"older", old},
		{"conflicting", conflicting},
	} {
		msg := push(tt.inventory, "session-2")
		if _, err := view.ApplySnapshot(msg); err == nil {
			t.Errorf("%s push accepted after session rotation", tt.label)
		}
		checkCurrent()
		if _, err := view.ApplyDelta(syncv1.Delta{
			Scope: scope, Baseline: newPush.Baseline, PreviousVersion: newPush.Version,
			Version: msg.Version, Digest: msg.Digest, Payload: msg.Payload, SessionGeneration: "session-2",
		}); err == nil {
			t.Errorf("%s delta accepted after session rotation", tt.label)
		}
		checkCurrent()
		if err := refresh(tt.label, "session-2", tt.inventory); !errors.Is(err, discovery.ErrStaleRefresh) {
			t.Errorf("%s refresh error = %v, want stale refresh", tt.label, err)
		}
		checkCurrent()
	}

	// Even identical bytes at a newer version do not let an older observation
	// extend the new version's deadline.
	pending, err := view.BeginRefresh(scope, "before-delta")
	if err != nil {
		t.Fatal(err)
	}
	next := current
	next.Version++
	nextPush := push(next, "session-2")
	delta := syncv1.Delta{
		Scope: scope, Baseline: newPush.Baseline, PreviousVersion: newPush.Version, Version: nextPush.Version,
		Digest: nextPush.Digest, Payload: nextPush.Payload, SessionGeneration: "session-2",
	}
	for range 2 {
		if resync, err := view.ApplyDelta(delta); err != nil || resync != nil {
			t.Fatalf("applying valid delta or duplicate: resync=%v error=%v", resync, err)
		}
	}
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		Scope: scope, RefreshID: pending.RefreshID, SessionGeneration: pending.SessionGeneration,
		Version: newPush.Version, Digest: newPush.Digest,
	}); !errors.Is(err, discovery.ErrStaleRefresh) {
		t.Fatalf("older digest-only refresh error = %v, want stale refresh", err)
	}
	p, _ := view.Partition(scope)
	if p.Version != nextPush.Version || !p.ValidUntil.Equal(deadline) {
		t.Errorf("inventory or deadline changed: version=%s, until=%v", p.Version, p.ValidUntil)
	}
}

func TestEndpointInventoryVersionsDoNotChangeOpaqueConfigCursors(t *testing.T) {
	t.Parallel()

	view := discovery.NewView(nil, time.Minute)
	view.BeginSession("session-1")
	payload := []byte(`{"endpoints":[]}`)
	scope := syncv1.StreamScope{
		Kind: syncv1.StreamEndpoints, ReleaseGroup: "group-a", PoolUID: "pool-1", BindingID: "binding-1",
	}
	for _, malformed := range []string{"v1", "0", "01", "18446744073709551616"} {
		if _, err := view.ApplySnapshot(snapshot(scope, "baseline", malformed, payload)); err == nil {
			t.Errorf("endpoint version %q accepted", malformed)
		}
	}
	config := syncv1.StreamScope{Kind: syncv1.StreamConfig, ReleaseGroup: "group-a"}
	for _, version := range []string{"commit-b", "commit-a"} {
		if _, err := view.ApplySnapshot(snapshot(config, "baseline", version, []byte(version))); err != nil {
			t.Fatalf("opaque config version %q was rejected: %v", version, err)
		}
	}
}
