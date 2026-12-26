package attempt_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type windowOwner struct {
	fakeLeaseOwner
	mode  string
	calls int
}

func (o *windowOwner) RenewLease(ctx context.Context, l plugin.Lease, _ string) (plugin.Lease, error) {
	o.calls++
	switch o.mode {
	case "lost":
		<-ctx.Done()
	case "rejected":
		return plugin.Lease{}, errors.New("rejected")
	case "unknown":
		return plugin.Lease{}, context.DeadlineExceeded
	case "mismatch":
		l.IdempotencyKey = "other"
	}
	l.ExpiresAt = time.Now().Add(4 * time.Second)
	return l, nil
}

func TestSplitLeaseWindow(t *testing.T) {
	for _, mode := range []string{"lost", "rejected", "unknown", "mismatch", "confirmed", "insufficient"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				auth, cancel := context.WithCancel(t.Context())
				defer cancel()
				proof := start.Add(2700 * time.Millisecond)
				parent := attempt.WithSendWindow(auth, 2200*time.Millisecond, func() bool { return time.Now().Before(proof) })
				timer := time.AfterFunc(time.Until(proof), cancel)
				defer timer.Stop()
				owner := &windowOwner{mode: mode}
				c := attempt.NewCoordinator(parent, "test", nil, attempt.Authorization{})
				err := c.RequestAdmit(parent, "quota", "v1", owner, func(_ context.Context, key string) (plugin.AdmitResult, error) {
					res := leaseResult("lease", plugin.LeaseScopeRequest, "k1", key, start)
					res.Lease.ExpiresAt = start.Add(4 * time.Second)
					if mode == "insufficient" {
						res.Lease.ExpiresAt = start.Add(2200 * time.Millisecond)
					}
					return res, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				ctx := c.Maintain(parent)
				cutoff := 100 * time.Millisecond
				switch mode {
				case "confirmed":
					cutoff = 2700 * time.Millisecond
				case "lost":
					cutoff = 1800 * time.Millisecond
				case "insufficient":
					cutoff = 0
				}
				if cutoff > 0 {
					time.Sleep(cutoff - time.Nanosecond)
					synctest.Wait()
					if !attempt.CanSend(ctx) {
						t.Fatalf("early stop %v", time.Since(start))
					}
					time.Sleep(time.Nanosecond)
				}
				synctest.Wait()
				if ctx.Err() == nil || attempt.CanSend(ctx) {
					t.Fatalf("still live at %v", time.Since(start))
				}
				if mode == "confirmed" && owner.calls == 0 {
					t.Fatal("missing renewal")
				}
				for range 2 {
					if err := c.Finish(context.WithoutCancel(parent), plugin.FinishReasonCanceled); err != nil {
						t.Fatal(err)
					}
				}
				if len(owner.releasedIDs()) != 1 || len(owner.finished) != 1 {
					t.Fatalf("cleanup %+v", owner)
				}
			})
		})
	}
}
