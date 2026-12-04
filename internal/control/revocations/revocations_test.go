package revocations_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestAuthorityPersistsMonotonicRevocationsAndPushesImmediately(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newMemoryStore()
	authority := revocations.NewAuthority(st)
	pushed := make(chan revocations.Snapshot, 1)
	authority.SetPublisher(func(snapshot revocations.Snapshot) {
		pushed <- snapshot
	})

	first, err := authority.Revoke(ctx, revocations.Request{
		RequestID:    "request-1",
		ReleaseGroup: "group-a",
		Kind:         revocations.KindCredential,
		VersionID:    "default/upstream@version-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Watermark != 1 {
		t.Fatalf("watermark = %d, want 1", first.Watermark)
	}
	select {
	case snapshot := <-pushed:
		if snapshot.Watermark != 1 || len(snapshot.Records) != 1 {
			t.Fatalf("push = %+v", snapshot)
		}
	case <-time.After(time.Second):
		t.Fatal("revocation was not pushed immediately after commit")
	}

	reopened := revocations.NewAuthority(st)
	second, err := reopened.Revoke(ctx, revocations.Request{
		RequestID:    "request-2",
		ReleaseGroup: "group-a",
		Kind:         revocations.KindPlugin,
		VersionID:    "default/plugin@version-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Watermark != 2 {
		t.Fatalf("watermark after reopen = %d, want 2", second.Watermark)
	}
	snapshot, err := reopened.Refresh(ctx, "group-a", 2)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Watermark != 2 || len(snapshot.Records) != 2 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if _, err := reopened.Refresh(ctx, "group-a", 3); !errors.Is(err, revocations.ErrStaleWatermark) {
		t.Fatalf("refresh ahead of authority error = %v", err)
	}
}

func TestViewNeverLowersWatermarkOrResurrectsRevokedVersion(t *testing.T) {
	t.Parallel()
	view := revocations.NewView("group-a", nil)
	newer := revocations.Snapshot{
		ReleaseGroup: "group-a",
		Watermark:    2,
		Records: []revocations.Record{{
			ReleaseGroup: "group-a",
			Kind:         revocations.KindCredential,
			VersionID:    "default/upstream@version-1",
			Watermark:    2,
		}},
	}
	if err := view.Renew(newer, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := view.ApplyPush(revocations.Snapshot{
		ReleaseGroup: "group-a",
		Watermark:    1,
	}); !errors.Is(err, revocations.ErrStaleWatermark) {
		t.Fatalf("rollback push error = %v", err)
	}
	if view.Watermark() != 2 {
		t.Fatalf("watermark lowered to %d", view.Watermark())
	}
	if !view.IsRevoked(revocations.KindCredential, "default/upstream@version-1") {
		t.Fatal("rollback resurrected a revoked credential")
	}
	before := view.ValidUntil()
	if err := view.Renew(revocations.Snapshot{
		ReleaseGroup: "group-a",
		Watermark:    1,
	}, time.Now().Add(2*time.Minute)); !errors.Is(err, revocations.ErrStaleWatermark) {
		t.Fatalf("stale renewal error = %v", err)
	}
	if !view.ValidUntil().Equal(before) {
		t.Fatal("stale authoritative read extended the view deadline")
	}
}

func TestHardDeadlineCancelsOnlyAssociatedInflightStreams(t *testing.T) {
	t.Parallel()
	canceler := revocations.NewStreamCanceler()
	view := revocations.NewView("group-a", canceler)
	revokedCtx, releaseRevoked := canceler.Track(
		context.Background(),
		revocations.KindCredential,
		"default/upstream@version-1",
	)
	defer releaseRevoked()
	otherCtx, releaseOther := canceler.Track(
		context.Background(),
		revocations.KindCredential,
		"default/other@version-1",
	)
	defer releaseOther()

	err := view.ApplyPush(revocations.Snapshot{
		ReleaseGroup: "group-a",
		Watermark:    1,
		Records: []revocations.Record{{
			ReleaseGroup:   "group-a",
			Kind:           revocations.KindCredential,
			VersionID:      "default/upstream@version-1",
			Watermark:      1,
			CancelInFlight: true,
			HardDeadline:   time.Now().Add(-time.Millisecond),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-revokedCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("hard revocation did not cancel its associated stream")
	}
	select {
	case <-otherCtx.Done():
		t.Fatal("hard revocation canceled an unrelated stream")
	default:
	}
}

func TestOrdinaryRevocationDoesNotCancelPinnedInflightStream(t *testing.T) {
	t.Parallel()
	canceler := revocations.NewStreamCanceler()
	view := revocations.NewView("group-a", canceler)
	streamCtx, release := canceler.Track(
		context.Background(),
		revocations.KindCredential,
		"default/upstream@version-1",
	)
	defer release()
	if err := view.ApplyPush(revocations.Snapshot{
		ReleaseGroup: "group-a",
		Watermark:    1,
		Records: []revocations.Record{{
			ReleaseGroup: "group-a",
			Kind:         revocations.KindCredential,
			VersionID:    "default/upstream@version-1",
			Watermark:    1,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-streamCtx.Done():
		t.Fatal("ordinary revocation canceled a pinned in-flight stream")
	default:
	}
	if !view.IsRevoked(revocations.KindCredential, "default/upstream@version-1") {
		t.Fatal("ordinary revocation did not reject new use")
	}
}

type memoryStore struct {
	mu      sync.Mutex
	objects map[store.Key]store.Object
}

func newMemoryStore() *memoryStore {
	return &memoryStore{objects: make(map[store.Key]store.Object)}
}

func (s *memoryStore) Name() string { return "memory" }
func (s *memoryStore) Close(context.Context) error {
	return nil
}
func (s *memoryStore) Snapshot(_ context.Context, key store.Key) (store.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	obj, ok := s.objects[key]
	if !ok {
		return store.Object{}, store.ErrNotFound
	}
	obj.Payload = append([]byte(nil), obj.Payload...)
	return obj, nil
}
func (s *memoryStore) Txn(ctx context.Context, fn func(store.Txn) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	working := make(map[store.Key]store.Object, len(s.objects))
	for key, obj := range s.objects {
		obj.Payload = append([]byte(nil), obj.Payload...)
		working[key] = obj
	}
	if err := fn(&memoryTxn{objects: working}); err != nil {
		return err
	}
	s.objects = working
	return ctx.Err()
}

type memoryTxn struct {
	objects map[store.Key]store.Object
}

func (t *memoryTxn) Get(_ context.Context, key store.Key) (store.Object, error) {
	obj, ok := t.objects[key]
	if !ok {
		return store.Object{}, store.ErrNotFound
	}
	obj.Payload = append([]byte(nil), obj.Payload...)
	return obj, nil
}
func (t *memoryTxn) Put(_ context.Context, obj store.Object, expected string) error {
	current, ok := t.objects[obj.Key]
	if (!ok && expected != "") || (ok && current.Revision != expected) {
		return store.ErrConflict
	}
	obj.Payload = append([]byte(nil), obj.Payload...)
	t.objects[obj.Key] = obj
	return nil
}
func (t *memoryTxn) Delete(_ context.Context, key store.Key, expected string) error {
	current, ok := t.objects[key]
	if !ok {
		return store.ErrNotFound
	}
	if current.Revision != expected {
		return store.ErrConflict
	}
	delete(t.objects, key)
	return nil
}
func (t *memoryTxn) CommitReleaseAtomic(context.Context, store.CommitReleaseRequest) (store.CommitReleaseResult, error) {
	return store.CommitReleaseResult{}, store.ErrNotSupported
}
