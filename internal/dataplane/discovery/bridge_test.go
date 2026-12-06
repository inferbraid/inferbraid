package discovery_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	ctrldiscovery "github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	dpdiscovery "github.com/inferbraid/inferbraid/internal/dataplane/discovery"
	"github.com/inferbraid/inferbraid/internal/testutil"
)

type fixedClock struct{ now time.Time }

func (c *fixedClock) Now() time.Time { return c.now }

func TestAuthoritativeRefreshUpdatesLocalViewAndOldGenerationCannotRenew(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Unix(20_000, 0)
	clock := testutil.NewVirtualClock(now)
	controlClock := &fixedClock{now: now}
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "discovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	authority := ctrldiscovery.NewAuthority(st, ctrldiscovery.Options{Now: controlClock.Now})
	key := ctrldiscovery.BindingKey{Namespace: "default", PoolUID: "pool-1", BindingID: "binding-1"}
	if err := authority.CreateBinding(ctx, key, ctrldiscovery.Definition{Source: "k8s.service"}); err != nil {
		t.Fatal(err)
	}
	writer, err := authority.HandoffWriter(ctx, key, ctrldiscovery.HandoffWriterRequest{
		ExpectedGeneration: 0, WriterID: "operator-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	service := ctrldiscovery.NewRefreshService(authority, "group-1")
	scope := syncv1.StreamScope{
		Kind: syncv1.StreamEndpoints, ReleaseGroup: "group-1",
		PoolUID: key.PoolUID, BindingID: key.BindingID,
	}
	bridge := dpdiscovery.NewBridge(clock, 30*time.Second, 10*time.Second)
	bridge.BeginSession("session-1")
	bridge.Need(scope, dpdiscovery.NeedActive, true)

	refresh := bridge.DueRefreshes()
	if len(refresh) != 1 {
		t.Fatalf("due refreshes = %#v", refresh)
	}
	if err := authority.RegisterRefresh(ctx, key, ctrldiscovery.RefreshRegistration{
		RefreshID: refresh[0].RefreshID, InstanceID: "dp-1", SessionGeneration: "session-1",
	}); err != nil {
		t.Fatal(err)
	}
	round, err := service.Claim(ctx, key, "claim-1", writer)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := service.Observe(ctx, key, round, 2, []ctrldiscovery.Endpoint{{
		ID: "ep-1", InstanceGeneration: "g1", Address: "http://127.0.0.1:8000",
	}})
	if err != nil {
		t.Fatal(err)
	}
	results, err := service.RefreshResults(key, ack)
	if err != nil || len(results) != 1 {
		t.Fatalf("refresh results = %#v, %v", results, err)
	}
	if err := bridge.ApplyRefresh(results[0]); err != nil {
		t.Fatal(err)
	}
	attempt, err := bridge.Endpoints(scope, dpdiscovery.Strict)
	if err != nil || len(attempt.Endpoints) != 1 || attempt.Endpoints[0].ID != "ep-1" {
		t.Fatalf("attempt after first refresh = %#v, %v", attempt, err)
	}

	// A complete push can remove endpoints from new attempts immediately, but
	// it does not extend freshness; the next authoritative refresh does.
	removed, err := authority.ReplaceInventory(ctx, key, ctrldiscovery.ReplaceInventoryRequest{
		WriterID: writer.WriterID, WriterGeneration: writer.Generation, Version: 3,
		Endpoints: []ctrldiscovery.Endpoint{},
	})
	if err != nil {
		t.Fatal(err)
	}
	push, err := ctrldiscovery.SnapshotMessage("group-1", key, "session-1", removed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.Snapshot(push); err != nil {
		t.Fatal(err)
	}
	if _, err := bridge.Endpoints(scope, dpdiscovery.Strict); !errors.Is(err, dpdiscovery.ErrNoEligibleTarget) {
		t.Fatalf("removed endpoint still selectable: %v", err)
	}

	controlClock.now = controlClock.now.Add(25 * time.Second)
	clock.Advance(25 * time.Second)
	refresh = bridge.DueRefreshes()
	if len(refresh) != 1 {
		t.Fatalf("second due refreshes = %#v", refresh)
	}
	if err := authority.RegisterRefresh(ctx, key, ctrldiscovery.RefreshRegistration{
		RefreshID: refresh[0].RefreshID, InstanceID: "dp-1", SessionGeneration: "session-1",
	}); err != nil {
		t.Fatal(err)
	}
	round2, err := service.Claim(ctx, key, "claim-2", writer)
	if err != nil {
		t.Fatal(err)
	}
	ack2, err := service.Observe(ctx, key, round2, 4, []ctrldiscovery.Endpoint{{
		ID: "ep-2", InstanceGeneration: "g2", Address: "http://127.0.0.1:8001",
	}})
	if err != nil {
		t.Fatal(err)
	}
	results2, err := service.RefreshResults(key, ack2)
	if err != nil || len(results2) != 1 {
		t.Fatalf("second refresh results = %#v, %v", results2, err)
	}
	if err := bridge.ApplyRefresh(results2[0]); err != nil {
		t.Fatal(err)
	}
	attempt, err = bridge.Endpoints(scope, dpdiscovery.Strict)
	if err != nil || len(attempt.Endpoints) != 1 || attempt.Endpoints[0].ID != "ep-2" {
		t.Fatalf("attempt after second refresh = %#v, %v", attempt, err)
	}
	if err := bridge.RecheckEndpoint(scope, dpdiscovery.Endpoint{
		ID: "ep-1", Generation: "g1", Address: "http://127.0.0.1:8000",
	}); err == nil {
		t.Fatal("removed endpoint generation was not rejected")
	}

	// A writer handoff invalidates an old round; it cannot renew old data.
	if _, err := authority.HandoffWriter(ctx, key, ctrldiscovery.HandoffWriterRequest{
		ExpectedGeneration: writer.Generation, WriterID: "operator-2",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Observe(ctx, key, round2, 5, []ctrldiscovery.Endpoint{{
		ID: "ep-1", InstanceGeneration: "g1", Address: "http://127.0.0.1:8000",
	}}); err == nil {
		t.Fatal("old writer generation renewed an observation")
	}
	if err := bridge.ApplyRefresh(syncv1.RefreshResult{
		RefreshID: "old-session", Scope: scope, Version: "4",
		Digest: "", SessionGeneration: "session-old",
	}); !errors.Is(err, dpdiscovery.ErrStaleSession) {
		t.Fatalf("old session refresh = %v", err)
	}
}
