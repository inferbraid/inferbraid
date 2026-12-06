package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
)

func TestDiscoverySyncReportsSupersededObservationWithoutReplacingInventory(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "discovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	authority := discovery.NewAuthority(st, discovery.Options{})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "pool-1", BindingID: "binding-1"}
	if err := authority.CreateBinding(ctx, key, discovery.Definition{Source: "service"}); err != nil {
		t.Fatal(err)
	}
	writer, err := authority.HandoffWriter(ctx, key, discovery.HandoffWriterRequest{WriterID: "fixture-writer"})
	if err != nil {
		t.Fatal(err)
	}
	replace := func(version uint64) discovery.Inventory {
		t.Helper()
		result, err := authority.ReplaceInventory(ctx, key, discovery.ReplaceInventoryRequest{
			WriterID: writer.WriterID, WriterGeneration: writer.Generation, Version: version,
			Endpoints: []discovery.Endpoint{},
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	inventory := replace(1)
	reg := discovery.RefreshRegistration{
		RefreshID: "refresh-1", ReleaseGroup: "default", InstanceID: "dp-1", SessionGeneration: "session-1",
	}
	if err := authority.RegisterRefresh(ctx, key, reg); err != nil {
		t.Fatal(err)
	}
	round, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
		ClaimID: "claim-1", WriterID: writer.WriterID, WriterGeneration: writer.Generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authority.AcknowledgeObservation(ctx, key, discovery.ObservationResult{
		RoundID: round.RoundID, WriterID: writer.WriterID, WriterGeneration: writer.Generation,
		InventoryVersion: inventory.Version, InventoryDigest: inventory.Digest,
	}); err != nil {
		t.Fatal(err)
	}
	replace(2)
	plan, err := json.Marshal(planv1.Plan{Pools: []planv1.BackendPool{{UID: key.PoolUID, DiscoveryBindingID: key.BindingID}}})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := release.Snapshot{
		ReleaseGroup:      "default",
		CommittedRevision: "rev-1",
		Releases:          map[string]release.ReleaseRecord{"rel-1": {CandidateRevision: "rev-1", Plan: plan}},
	}
	tracker := newDiscoverySessionTracker()
	messages := pendingDiscoveryMessages(ctx, authority, "default", snapshot, reg.InstanceID, reg.SessionGeneration, tracker)
	if len(messages) != 2 || messages[0].Snapshot == nil || messages[0].Snapshot.Version != "2" ||
		messages[1].Nack == nil || messages[1].Nack.Reason != "refresh_superseded" || messages[1].Nack.ReleaseID != reg.RefreshID {
		t.Fatalf("delivery = %+v, want the current inventory and a retryable superseded observation", messages)
	}
	if repeat := pendingDiscoveryMessages(ctx, authority, "default", snapshot, reg.InstanceID, reg.SessionGeneration, tracker); len(repeat) != 0 {
		t.Fatalf("superseded observation was delivered again: %+v", repeat)
	}
}

func TestDiscoverySyncRefreshUsesSessionGroupAndReferencedPlan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	authority := discovery.NewAuthority(st, discovery.Options{})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "pool-1", BindingID: "binding-1"}
	if err := authority.CreateBinding(ctx, key, discovery.Definition{Source: "service"}); err != nil {
		t.Fatal(err)
	}
	writer, err := authority.HandoffWriter(ctx, key, discovery.HandoffWriterRequest{WriterID: "fixture-writer"})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := json.Marshal(planv1.Plan{ReleaseGroup: "blue", Pools: []planv1.BackendPool{
		{UID: key.PoolUID, DiscoveryBindingID: key.BindingID},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, group, session string
		referenced           bool
	}{
		{name: "unreferenced binding", group: "blue", session: "current"},
		{name: "different group", group: "green", session: "current", referenced: true},
		{name: "older generation", group: "blue", session: "old", referenced: true},
		{name: "current group and session", group: "blue", session: "current", referenced: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := release.Snapshot{
				ReleaseGroup: "blue",
				Releases: map[string]release.ReleaseRecord{
					"release": {CandidateRevision: "revision", Plan: plan},
				},
			}
			if tt.referenced {
				snapshot.CommittedRevision = "revision"
			}
			out, err := handleInboundDiscoveryMessage(ctx, authority, snapshot, "dp-1", "current", nil, syncv1.ControlMessage{
				Refresh: &syncv1.Refresh{RefreshID: tt.name, SessionGeneration: tt.session, Scope: syncv1.StreamScope{
					Kind: syncv1.StreamEndpoints, ReleaseGroup: tt.group, PoolUID: key.PoolUID, BindingID: key.BindingID,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			allowed := tt.referenced && tt.group == "blue" && tt.session == "current"
			if allowed && len(out) != 0 || !allowed && (len(out) != 1 || out[0].Nack == nil) {
				t.Fatalf("allowed=%t, replies=%+v", allowed, out)
			}
		})
	}
	round, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
		ClaimID: "claim", WriterID: writer.WriterID, WriterGeneration: writer.Generation,
	})
	if err != nil || len(round.Refreshes) != 1 || round.Refreshes[0].ReleaseGroup != "blue" ||
		round.Refreshes[0].InstanceID != "dp-1" || round.Refreshes[0].SessionGeneration != "current" {
		t.Fatalf("round = %+v, error: %v", round, err)
	}
}
