package release_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

type expiryStore struct {
	*sqlite.Store
	attempts int
}

func (s *expiryStore) Txn(ctx context.Context, fn func(store.Txn) error) error {
	s.attempts++
	return s.Store.Txn(ctx, func(tx store.Txn) error {
		if err := fn(tx); err != nil {
			return err
		}
		// Roll back the first scan and the first attempt after the deadline.
		if s.attempts == 1 || s.attempts == 3 {
			return store.ErrConflict
		}
		return nil
	})
}

func TestExpiryLoopRecoversAndRefreshesWithoutIdleWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		db, err := sqlite.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close(context.Background())
		st := &expiryStore{Store: db}
		scanner := release.NewCoordinator("default", st, nil)
		done := make(chan error, 1)
		go func() { done <- scanner.RunExpiryLoop(ctx, time.Second) }()
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()

		// A different coordinator creates the candidate after the transient
		// error. The scanning coordinator has never seen this group.
		writer := release.NewCoordinator("default", db, nil)
		bootstrapMember(t, ctx, writer)
		deadline := time.Now().Add(time.Second)
		req := release.ReleaseRequest{
			ReleaseID: "candidate", BaseRevision: "rev-1", CandidateRevision: "rev-2",
			PlanDigest: "sha256:two", WarmDeadline: deadline,
		}
		if _, err := writer.BeginRelease(ctx, req); err != nil {
			t.Fatal(err)
		}
		revision := func() string {
			t.Helper()
			obj, err := db.Snapshot(t.Context(), store.Key{Namespace: "_system", Kind: "release_group_state", Name: "default"})
			if err != nil {
				t.Fatal(err)
			}
			return obj.Revision
		}
		before := revision()
		time.Sleep(750 * time.Millisecond)
		synctest.Wait()
		if scanner.Snapshot().Warming == nil || revision() != before {
			t.Fatal("scan must observe the new candidate without rewriting it before its deadline")
		}

		time.Sleep(time.Second)
		synctest.Wait()
		if scanner.Snapshot().Warming == nil || revision() != before {
			t.Fatal("failed expiry commit changed the authoritative or local candidate")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		snapshot := release.NewCoordinator("default", db, nil).Snapshot()
		got := snapshot.Releases[req.ReleaseID]
		if got.Status != release.StatusFailed || got.FailureReason != "warm_deadline_exceeded" ||
			!got.WarmDeadline.Equal(deadline) || snapshot.CommittedRevision != "rev-1" ||
			snapshot.Warming != nil || snapshot.Members["dp-1"].State != release.MemberUnknown {
			t.Fatalf("unexpected release after retry: %+v", snapshot)
		}
		after := revision()
		time.Sleep(2 * time.Second)
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("loop exit: %v", err)
		}
		if st.attempts != 6 || revision() != after {
			t.Fatalf("scans=%d, idle revision %q -> %q", st.attempts, after, revision())
		}
	})
}
