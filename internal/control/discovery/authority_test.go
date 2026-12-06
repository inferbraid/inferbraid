package discovery_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	return c.now
}

type fakeConsulDiscoveryClient struct {
	authority  *discovery.Authority
	key        discovery.BindingKey
	writerID   string
	generation uint64
}

func (c *fakeConsulDiscoveryClient) replace(
	ctx context.Context,
	version uint64,
	endpoints []discovery.Endpoint,
) (discovery.Inventory, error) {
	return c.authority.ReplaceInventory(ctx, c.key, discovery.ReplaceInventoryRequest{
		WriterID:         c.writerID,
		WriterGeneration: c.generation,
		Version:          version,
		Endpoints:        endpoints,
	})
}

func openAuthority(
	t *testing.T,
	clock *fakeClock,
	options discovery.Options,
) *discovery.Authority {
	t.Helper()
	path := filepath.Join(t.TempDir(), "discovery.db")
	st, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	options.Now = clock.Now
	return discovery.NewAuthority(st, options)
}

func createBinding(
	ctx context.Context,
	t *testing.T,
	authority *discovery.Authority,
	key discovery.BindingKey,
) {
	t.Helper()
	err := authority.CreateBinding(ctx, key, discovery.Definition{
		Source:      "consul",
		AddressMode: "service",
		Selector:    map[string]string{"service": key.BindingID},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func handoff(
	ctx context.Context,
	t *testing.T,
	authority *discovery.Authority,
	key discovery.BindingKey,
	expected uint64,
	writerID string,
) discovery.WriterLease {
	t.Helper()
	lease, err := authority.HandoffWriter(ctx, key, discovery.HandoffWriterRequest{
		ExpectedGeneration: expected,
		WriterID:           writerID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func TestOldAndNewBindingsCoexistEmptyAndRetire(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 12, 4, 6, 0, 0, 0, time.UTC)}
	authority := openAuthority(t, clock, discovery.Options{})
	oldKey := discovery.BindingKey{Namespace: "default", PoolUID: "pool-uid", BindingID: "binding-old"}
	newKey := discovery.BindingKey{Namespace: "default", PoolUID: "pool-uid", BindingID: "binding-new"}
	createBinding(ctx, t, authority, oldKey)
	createBinding(ctx, t, authority, newKey)

	oldWriter := handoff(ctx, t, authority, oldKey, 0, "consul-old")
	newWriter := handoff(ctx, t, authority, newKey, 0, "consul-new")
	oldClient := &fakeConsulDiscoveryClient{
		authority: authority, key: oldKey, writerID: oldWriter.WriterID, generation: oldWriter.Generation,
	}
	newClient := &fakeConsulDiscoveryClient{
		authority: authority, key: newKey, writerID: newWriter.WriterID, generation: newWriter.Generation,
	}

	oldInventory, err := oldClient.replace(ctx, 1, []discovery.Endpoint{{
		ID: "old-1", InstanceGeneration: "pod-a", Address: "http://old.example.test",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if oldInventory.Digest == "" || len(oldInventory.Endpoints) != 1 {
		t.Fatalf("old inventory = %+v", oldInventory)
	}
	if _, err := newClient.replace(ctx, 1, []discovery.Endpoint{{
		ID: "new-1", InstanceGeneration: "pod-b", Address: "http://new.example.test",
	}}); err != nil {
		t.Fatal(err)
	}

	for _, ref := range []discovery.Reference{
		{ID: "warm-release", Kind: discovery.ReferenceWarmup},
		{ID: "serving-plan", Kind: discovery.ReferenceInService},
		{ID: "request-1", Kind: discovery.ReferenceInFlight},
	} {
		if err := authority.AcquireReference(ctx, oldKey, ref); err != nil {
			t.Fatal(err)
		}
	}
	if err := authority.RetireBinding(ctx, oldKey); !errors.Is(err, discovery.ErrBindingInUse) {
		t.Fatalf("retire referenced binding: %v", err)
	}

	empty, err := newClient.replace(ctx, 2, []discovery.Endpoint{})
	if err != nil {
		t.Fatal(err)
	}
	if empty.Endpoints == nil || len(empty.Endpoints) != 0 {
		t.Fatalf("explicit empty inventory = %#v", empty.Endpoints)
	}
	if _, err := newClient.replace(ctx, 1, []discovery.Endpoint{{
		ID: "late", InstanceGeneration: "pod-late", Address: "http://late.example.test",
	}}); !errors.Is(err, discovery.ErrStaleInventory) {
		t.Fatalf("late inventory restored an empty binding: %v", err)
	}
	newSnapshot, err := authority.Snapshot(ctx, newKey)
	if err != nil {
		t.Fatal(err)
	}
	if newSnapshot.Inventory.Version != 2 || len(newSnapshot.Inventory.Endpoints) != 0 {
		t.Fatalf("new snapshot inventory = %+v", newSnapshot.Inventory)
	}
	oldSnapshot, err := authority.Snapshot(ctx, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(oldSnapshot.Inventory.Endpoints) != 1 {
		t.Fatalf("old binding was overwritten: %+v", oldSnapshot.Inventory)
	}

	for _, refID := range []string{"warm-release", "serving-plan", "request-1"} {
		if err := authority.ReleaseReference(ctx, oldKey, refID); err != nil {
			t.Fatal(err)
		}
	}
	if err := authority.RetireBinding(ctx, oldKey); err != nil {
		t.Fatal(err)
	}
	if _, err := oldClient.replace(ctx, 2, nil); !errors.Is(err, discovery.ErrRetired) {
		t.Fatalf("late old update: %v", err)
	}
	if err := authority.CreateBinding(ctx, oldKey, discovery.Definition{Source: "consul"}); !errors.Is(err, discovery.ErrRetired) {
		t.Fatalf("rollback resurrected retired binding: %v", err)
	}
}

func TestWriterTakeoverInvalidatesClaimedRounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 12, 4, 7, 0, 0, 0, time.UTC)}
	authority := openAuthority(t, clock, discovery.Options{})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "pool-uid", BindingID: "binding"}
	createBinding(ctx, t, authority, key)
	first := handoff(ctx, t, authority, key, 0, "consul-a")
	firstClient := &fakeConsulDiscoveryClient{
		authority: authority, key: key, writerID: first.WriterID, generation: first.Generation,
	}
	inventory, err := firstClient.replace(ctx, 1, []discovery.Endpoint{{
		ID: "endpoint-1", InstanceGeneration: "instance-1", Address: "http://one.example.test",
	}})
	if err != nil {
		t.Fatal(err)
	}

	if err := authority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
		RefreshID: "refresh-before", InstanceID: "dp-1", SessionGeneration: "session-1",
	}); err != nil {
		t.Fatal(err)
	}
	round, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
		ClaimID: "claim-a", WriterID: first.WriterID, WriterGeneration: first.Generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
		ClaimID: "claim-a", WriterID: first.WriterID, WriterGeneration: first.Generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	if duplicate.RoundID != round.RoundID || len(duplicate.Refreshes) != 1 {
		t.Fatalf("duplicate claim changed scope: first=%+v duplicate=%+v", round, duplicate)
	}

	if err := authority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
		RefreshID: "refresh-after", InstanceID: "dp-2", SessionGeneration: "session-2",
	}); err != nil {
		t.Fatal(err)
	}
	second := handoff(ctx, t, authority, key, first.Generation, "consul-b")
	if _, err := authority.HandoffWriter(ctx, key, discovery.HandoffWriterRequest{
		ExpectedGeneration: first.Generation,
		WriterID:           "consul-c",
	}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale writer CAS: %v", err)
	}
	if _, err := authority.AcknowledgeObservation(ctx, key, discovery.ObservationResult{
		RoundID:          round.RoundID,
		WriterID:         first.WriterID,
		WriterGeneration: first.Generation,
		InventoryVersion: inventory.Version,
		InventoryDigest:  inventory.Digest,
	}); !errors.Is(err, discovery.ErrStaleWriter) {
		t.Fatalf("late old acknowledgement: %v", err)
	}
	if _, err := firstClient.replace(ctx, 2, nil); !errors.Is(err, discovery.ErrStaleWriter) {
		t.Fatalf("old writer update after takeover: %v", err)
	}
	if _, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
		ClaimID: "claim-b", WriterID: second.WriterID, WriterGeneration: second.Generation,
	}); !errors.Is(err, discovery.ErrNoPendingRefresh) {
		t.Fatalf("takeover borrowed old refresh association: %v", err)
	}

	if err := authority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
		RefreshID: "refresh-new-session", InstanceID: "dp-2", SessionGeneration: "session-3",
	}); err != nil {
		t.Fatal(err)
	}
	newRound, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
		ClaimID: "claim-b", WriterID: second.WriterID, WriterGeneration: second.Generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(newRound.Refreshes) != 1 || newRound.Refreshes[0].RefreshID != "refresh-new-session" {
		t.Fatalf("new round refreshes = %+v", newRound.Refreshes)
	}
}

func TestObservationScopeDigestAndAuthoritativeAck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)}
	authority := openAuthority(t, clock, discovery.Options{})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "pool-uid", BindingID: "binding"}
	createBinding(ctx, t, authority, key)
	writer := handoff(ctx, t, authority, key, 0, "consul")
	client := &fakeConsulDiscoveryClient{
		authority: authority, key: key, writerID: writer.WriterID, generation: writer.Generation,
	}
	first, err := client.replace(ctx, 1, []discovery.Endpoint{{
		ID: "endpoint-1", InstanceGeneration: "instance-1", Address: "http://one.example.test",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := authority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
		RefreshID: "refresh-1", InstanceID: "dp-1", SessionGeneration: "session-1",
	}); err != nil {
		t.Fatal(err)
	}
	clock.now = clock.now.Add(time.Second)
	round, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
		ClaimID: "claim-1", WriterID: writer.WriterID, WriterGeneration: writer.Generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !round.ClaimedAt.Equal(clock.now) {
		t.Fatalf("claimed at = %v, want %v", round.ClaimedAt, clock.now)
	}
	if err := authority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
		RefreshID: "refresh-2", InstanceID: "dp-2", SessionGeneration: "session-2",
	}); err != nil {
		t.Fatal(err)
	}

	second, err := client.replace(ctx, 2, []discovery.Endpoint{{
		ID: "endpoint-2", InstanceGeneration: "instance-2", Address: "http://two.example.test",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := authority.AcknowledgeObservation(ctx, key, discovery.ObservationResult{
		RoundID:          round.RoundID,
		WriterID:         writer.WriterID,
		WriterGeneration: writer.Generation,
		InventoryVersion: first.Version,
		InventoryDigest:  first.Digest,
	}); !errors.Is(err, discovery.ErrInventoryMismatch) {
		t.Fatalf("stale digest acknowledgement: %v", err)
	}

	clock.now = clock.now.Add(time.Second)
	ack, err := authority.AcknowledgeObservation(ctx, key, discovery.ObservationResult{
		RoundID:          round.RoundID,
		WriterID:         writer.WriterID,
		WriterGeneration: writer.Generation,
		InventoryVersion: second.Version,
		InventoryDigest:  second.Digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ack.Refreshes) != 1 || ack.Refreshes[0].RefreshID != "refresh-1" {
		t.Fatalf("ack refresh scope = %+v", ack.Refreshes)
	}
	if ack.Inventory.Version != second.Version || ack.Inventory.Digest != second.Digest {
		t.Fatalf("ack inventory = %+v, want %+v", ack.Inventory, second)
	}
	if !ack.AcknowledgedAt.Equal(clock.now) {
		t.Fatalf("acknowledged at = %v, want %v", ack.AcknowledgedAt, clock.now)
	}

	next, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
		ClaimID: "claim-2", WriterID: writer.WriterID, WriterGeneration: writer.Generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Refreshes) != 1 || next.Refreshes[0].RefreshID != "refresh-2" {
		t.Fatalf("next round refresh scope = %+v", next.Refreshes)
	}
}

func TestObservationLimitsAreBounded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
	authority := openAuthority(t, clock, discovery.Options{
		MaxPendingRefreshes: 2,
		MaxRefreshBatch:     1,
		MaxInFlightRounds:   1,
	})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "pool-uid", BindingID: "binding"}
	createBinding(ctx, t, authority, key)
	for _, id := range []string{"refresh-1", "refresh-2"} {
		if err := authority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
			RefreshID: id, InstanceID: "dp", SessionGeneration: "session",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := authority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
		RefreshID: "refresh-3", InstanceID: "dp", SessionGeneration: "session",
	}); !errors.Is(err, discovery.ErrQueueFull) {
		t.Fatalf("register over queue limit: %v", err)
	}
	writer := handoff(ctx, t, authority, key, 0, "consul")
	round, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
		ClaimID: "claim-1", WriterID: writer.WriterID, WriterGeneration: writer.Generation,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(round.Refreshes) != 1 {
		t.Fatalf("batch size = %d", len(round.Refreshes))
	}
	if _, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
		ClaimID: "claim-2", WriterID: writer.WriterID, WriterGeneration: writer.Generation,
	}); !errors.Is(err, discovery.ErrTooManyInFlight) {
		t.Fatalf("claim over in-flight limit: %v", err)
	}
}

func TestRefreshIDsAreIndependentAndExpiredClaimsRecover(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clock := &fakeClock{now: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
	authority := openAuthority(t, clock, discovery.Options{
		MaxPendingRefreshes: 4, MaxInFlightRounds: 1, ClaimTTL: 5 * time.Second, RefreshTTL: time.Minute,
	})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "pool-uid", BindingID: "binding"}
	createBinding(ctx, t, authority, key)
	writer := handoff(ctx, t, authority, key, 0, "writer")
	inventory, err := authority.ReplaceInventory(ctx, key, discovery.ReplaceInventoryRequest{
		WriterID: writer.WriterID, WriterGeneration: writer.Generation, Version: 1, Endpoints: []discovery.Endpoint{},
	})
	if err != nil {
		t.Fatal(err)
	}
	registrations := []discovery.RefreshRegistration{
		{RefreshID: "refresh-1", ReleaseGroup: "blue", InstanceID: "dp-1", SessionGeneration: "one"},
		{RefreshID: "refresh-1", ReleaseGroup: "blue", InstanceID: "dp-2", SessionGeneration: "one"},
		{RefreshID: "refresh-1", ReleaseGroup: "blue", InstanceID: "dp-1", SessionGeneration: "two"},
		{RefreshID: "refresh-1", ReleaseGroup: "green", InstanceID: "dp-1", SessionGeneration: "one"},
	}
	for _, reg := range registrations {
		if err := authority.RegisterRefresh(ctx, key, reg); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(id string) discovery.ObservationRound {
		t.Helper()
		round, err := authority.ClaimObservation(ctx, key, discovery.ClaimObservationRequest{
			ClaimID: id, WriterID: writer.WriterID, WriterGeneration: writer.Generation,
		})
		if err != nil || len(round.Refreshes) != len(registrations) {
			t.Fatalf("round = %+v, error: %v", round, err)
		}
		return round
	}
	ack := func(id string) error {
		t.Helper()
		_, err := authority.AcknowledgeObservation(ctx, key, discovery.ObservationResult{
			RoundID: id, WriterID: writer.WriterID, WriterGeneration: writer.Generation,
			InventoryVersion: inventory.Version, InventoryDigest: inventory.Digest,
		})
		return err
	}
	old := claim("old")
	clock.now = clock.now.Add(5 * time.Second)
	if err := ack(old.RoundID); !errors.Is(err, discovery.ErrRoundInvalidated) {
		t.Fatalf("expired round ack = %v", err)
	}
	replacement := claim("replacement")
	if err := ack(replacement.RoundID); err != nil {
		t.Fatal(err)
	}
	for _, reg := range registrations {
		acks, err := authority.AcknowledgedForRuntime(ctx, key, reg.ReleaseGroup, reg.InstanceID, reg.SessionGeneration)
		if err != nil || len(acks) != 1 || len(acks[0].Refreshes) != 1 || acks[0].Refreshes[0] != reg {
			t.Fatalf("acks for %+v = %+v, error: %v", reg, acks, err)
		}
	}
	clock.now = clock.now.Add(55 * time.Second) // Registrations expired before the replacement round.
	reg := registrations[0]
	if err := authority.RegisterRefresh(ctx, key, reg); err != nil {
		t.Fatal(err)
	}
	acks, err := authority.AcknowledgedForRuntime(ctx, key, reg.ReleaseGroup, reg.InstanceID, reg.SessionGeneration)
	if err != nil || len(acks) != 0 {
		t.Fatalf("expired acknowledgements = %+v, error: %v", acks, err)
	}
	if err := authority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
		RefreshID: "refresh-next", ReleaseGroup: reg.ReleaseGroup, InstanceID: reg.InstanceID, SessionGeneration: "reconnected",
	}); err != nil {
		t.Fatalf("stale registrations retained capacity: %v", err)
	}
}

func TestDiscoveryStateSurvivesStoreReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := &fakeClock{now: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)}
	path := filepath.Join(t.TempDir(), "persistent.db")
	st, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	authority := discovery.NewAuthority(st, discovery.Options{Now: clock.Now})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "pool-uid", BindingID: "binding"}
	createBinding(ctx, t, authority, key)
	writer := handoff(ctx, t, authority, key, 0, "consul")
	client := &fakeConsulDiscoveryClient{
		authority: authority, key: key, writerID: writer.WriterID, generation: writer.Generation,
	}
	want, err := client.replace(ctx, 7, []discovery.Endpoint{{
		ID: "endpoint-7", InstanceGeneration: "instance-7", Address: "http://seven.example.test",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}

	st, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	restored := discovery.NewAuthority(st, discovery.Options{Now: clock.Now})
	snapshot, err := restored.Snapshot(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Inventory.Version != want.Version || snapshot.Inventory.Digest != want.Digest {
		t.Fatalf("restored inventory = %+v, want %+v", snapshot.Inventory, want)
	}
	if snapshot.Writer != writer {
		t.Fatalf("restored writer = %+v, want %+v", snapshot.Writer, writer)
	}
}
