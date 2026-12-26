package withdrawal_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

type expiryStore struct {
	*sqlite.Store
	scans int
}

func (s *expiryStore) List(ctx context.Context, filter store.ListFilter) ([]store.Object, error) {
	s.scans++
	if s.scans == 1 {
		return nil, errors.New("transient list failure")
	}
	return s.Store.List(ctx, filter)
}

func TestExpiryLoopRecoversAfterListFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		db, err := sqlite.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close(context.Background())
		st := &expiryStore{Store: db}
		svc := withdrawal.New(st)
		if _, err := svc.Create(ctx, withdrawal.CreateRequest{
			ID: "w", ReleaseGroup: "rg", InstanceID: "dp-1", AdmissionGeneration: "1",
			CoverageVersion: "v1", ExpiresAt: time.Now().Add(time.Millisecond),
		}); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- svc.RunExpiryLoop(ctx, time.Second) }()
		time.Sleep(3500 * time.Millisecond)
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("loop exit: %v", err)
		}
		op, err := svc.Get(t.Context(), "w")
		if err != nil || st.scans != 3 || op.State != withdrawal.StateExpired || op.InstanceDrained || op.TerminationConfirmed {
			t.Fatalf("scans=%d op=%+v err=%v", st.scans, op, err)
		}
		// A second CP acting on a stale listing must not append another event.
		again, err := svc.Expire(t.Context(), "w", time.Now())
		if err != nil || len(again.Events) != 2 || !again.UpdatedAt.Equal(op.UpdatedAt) {
			t.Fatalf("repeated expiry: %+v err=%v", again, err)
		}
	})
}
