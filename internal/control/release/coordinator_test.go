package release_test

import (
	"context"
	"errors"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

type memTxn struct {
	parent *memStore
	commit store.CommitReleaseRequest
}

func (t *memTxn) Get(ctx context.Context, key store.Key) (store.Object, error) {
	_ = ctx
	obj, ok := t.parent.objects[key]
	if !ok {
		return store.Object{}, store.ErrNotFound
	}
	return obj, nil
}

func (t *memTxn) Put(ctx context.Context, obj store.Object, expectedRevision string) error {
	_ = ctx
	cur, err := t.Get(ctx, obj.Key)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if expectedRevision != "" && cur.Revision != expectedRevision {
		return store.ErrConflict
	}
	if errors.Is(err, store.ErrNotFound) && expectedRevision != "" {
		return store.ErrConflict
	}
	t.parent.objects[obj.Key] = obj
	return nil
}

func (t *memTxn) Delete(ctx context.Context, key store.Key, expectedRevision string) error {
	_ = ctx
	cur, err := t.Get(ctx, key)
	if err != nil {
		return err
	}
	if cur.Revision != expectedRevision {
		return store.ErrConflict
	}
	delete(t.parent.objects, key)
	return nil
}

func (t *memTxn) CommitReleaseAtomic(ctx context.Context, req store.CommitReleaseRequest) (store.CommitReleaseResult, error) {
	_ = ctx
	t.commit = req
	return store.CommitReleaseResult{DesiredRevision: req.CandidateRev, Committed: true}, nil
}

type memStore struct {
	objects map[store.Key]store.Object
	last    store.CommitReleaseRequest
}

func newMemStore() *memStore {
	return &memStore{objects: make(map[store.Key]store.Object)}
}

func (m *memStore) Name() string { return "mem" }

func (m *memStore) Close(ctx context.Context) error {
	_ = ctx
	return nil
}

func (m *memStore) Snapshot(ctx context.Context, key store.Key) (store.Object, error) {
	_ = ctx
	obj, ok := m.objects[key]
	if !ok {
		return store.Object{}, store.ErrNotFound
	}
	return obj, nil
}

func (m *memStore) Txn(_ context.Context, fn func(tx store.Txn) error) error {
	tx := &memTxn{parent: m}
	if err := fn(tx); err != nil {
		return err
	}
	if tx.commit.ReleaseID != "" {
		m.last = tx.commit
	}
	return nil
}

func TestHelloNegotiatesSyncVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := release.NewCoordinator("default", newMemStore(), []string{"sync/v1", "sync/v2"})

	ack, nack, err := c.HandleHello(ctx, syncv1.Hello{
		InstanceID:   "dp-1",
		SyncVersions: []string{"sync/v0", "sync/v2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if nack != nil {
		t.Fatalf("unexpected nack: %+v", nack)
	}
	if ack.SelectedSyncVersion != "sync/v2" {
		t.Fatalf("selected = %q", ack.SelectedSyncVersion)
	}
	if ack.SessionGeneration != "1" {
		t.Fatalf("session = %q", ack.SessionGeneration)
	}

	_, nack, err = c.HandleHello(ctx, syncv1.Hello{InstanceID: "dp-2", SyncVersions: []string{"sync/v9"}})
	if err != nil {
		t.Fatal(err)
	}
	if nack == nil || nack.Reason != "no_common_sync_version" {
		t.Fatalf("want version nack, got %+v", nack)
	}
}

func TestPrepareActivateHappyPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newMemStore()
	c := release.NewCoordinator("default", st, nil)

	hello, _, err := c.HandleHello(ctx, syncv1.Hello{InstanceID: "dp-1", SyncVersions: []string{"sync/v1"}})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = c.HandleHello(ctx, syncv1.Hello{InstanceID: "dp-2", SyncVersions: []string{"sync/v1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-1",
		CandidateRevision: "rev-1",
		PlanDigest:        "digest-abc",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-1"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	snap := c.Snapshot()
	if snap.CommittedRevision != "rev-1" {
		t.Fatalf("empty group did not commit: %+v", snap)
	}
	if snap.Members["dp-1"].State != release.MemberPending || snap.Members["dp-2"].State != release.MemberPending {
		t.Fatal("Hello sessions were admitted without RequestAdmission")
	}
	commands := c.CommandsForSession("dp-1", hello.SessionGeneration)
	if len(commands) != 1 || commands[0].Activate == nil {
		t.Fatalf("expected Activate, got %+v", commands)
	}
	act := *commands[0].Activate
	if act.Revision != "rev-1" || act.PlanDigest != "digest-abc" {
		t.Fatalf("activate = %+v", act)
	}
	if nack, err := c.HandleAppliedForSession(ctx, "dp-1", syncv1.Applied(act)); err != nil || nack != nil {
		t.Fatalf("applied nack: %+v, error: %v", nack, err)
	}
}

func TestPreparedStaleSessionNack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := release.NewCoordinator("default", newMemStore(), nil)

	_, _, err := c.HandleHello(ctx, syncv1.Hello{InstanceID: "dp-1", SyncVersions: []string{"sync/v1"}})
	if err != nil {
		t.Fatal(err)
	}
	ack2, _, err := c.HandleHello(ctx, syncv1.Hello{InstanceID: "dp-1", SyncVersions: []string{"sync/v1"}})
	if err != nil {
		t.Fatal(err)
	}
	if ack2.SessionGeneration != "2" {
		t.Fatalf("session = %q", ack2.SessionGeneration)
	}
	if _, err := c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-1",
		CandidateRevision: "rev-1",
		PlanDigest:        "d1",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-1"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	nack, err := c.HandlePrepared(ctx, "dp-1", syncv1.Prepared{
		ReleaseID:         "rel-1",
		CandidateRevision: "rev-1",
		PlanDigest:        "d1",
		SessionGeneration: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if nack == nil || nack.Reason != "stale_session" {
		t.Fatalf("want stale_session, got %+v", nack)
	}
}

func TestAdmissionGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := release.NewCoordinator("default", newMemStore(), nil)

	hello, _, err := c.HandleHello(ctx, syncv1.Hello{InstanceID: "dp-1", SyncVersions: []string{"sync/v1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-1",
		CandidateRevision: "rev-1",
		PlanDigest:        "digest-abc",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-1"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	commands := c.CommandsForSession("dp-1", hello.SessionGeneration)
	if len(commands) != 1 || commands[0].Activate == nil {
		t.Fatalf("expected Activate, got %+v", commands)
	}
	act := *commands[0].Activate
	if nack, err := c.HandleAppliedForSession(ctx, "dp-1", syncv1.Applied(act)); err != nil || nack != nil {
		t.Fatalf("applied nack: %+v, error: %v", nack, err)
	}
	granted, nack, err := c.HandleRequestAdmissionForSession(ctx, "dp-1", syncv1.RequestAdmission(act))
	if err != nil || nack != nil || granted == nil {
		t.Fatalf("admission grant: %+v, nack: %+v, error: %v", granted, nack, err)
	}
	if granted.AdmissionGeneration != "1" {
		t.Fatalf("admission gen = %q", granted.AdmissionGeneration)
	}
	snap := c.Snapshot()
	if snap.Members["dp-1"].State != release.MemberReady {
		t.Fatalf("state = %q", snap.Members["dp-1"].State)
	}
}
