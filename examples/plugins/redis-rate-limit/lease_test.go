package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

// newLeasePair creates two limiter instances sharing one backend, simulating
// two plugin processes (or two replicas) pointing at the same quota store.
func newLeasePair(t *testing.T, store backend, maxRPM, maxConcurrent int, ttlMS int64) (*limiter, *limiter) {
	t.Helper()
	cfg := config{
		Namespace: "quota/" + strings.ReplaceAll(t.Name(), "/", "_"),
		MaxRPM:    maxRPM, MaxConcurrent: maxConcurrent, LeaseTTLMS: ttlMS,
	}
	return &limiter{cfg: cfg, store: store}, &limiter{cfg: cfg, store: store}
}

func admitMust(t *testing.T, l *limiter, key, subject string) *pluginv1.AdmitResponse {
	t.Helper()
	got, err := admit(l, key, subject)
	if err != nil {
		t.Fatalf("admit(%s, %s): %v", key, subject, err)
	}
	return got
}

func renew(t *testing.T, l *limiter, lease *pluginv1.Lease) *pluginv1.Lease {
	t.Helper()
	resp, err := l.RenewLease(context.Background(), &pluginv1.LeaseRequest{Lease: lease})
	if err != nil {
		t.Fatalf("RenewLease(%s): %v", lease.GetId(), err)
	}
	if resp.GetLease() == nil {
		t.Fatal("renew returned no lease")
	}
	return resp.GetLease()
}

func release(t *testing.T, l *limiter, lease *pluginv1.Lease) {
	t.Helper()
	if _, err := l.ReleaseLease(context.Background(), &pluginv1.LeaseRequest{Lease: lease}); err != nil {
		t.Fatalf("ReleaseLease(%s): %v", lease.GetId(), err)
	}
}

func finish(t *testing.T, l *limiter, lease *pluginv1.Lease) {
	t.Helper()
	if _, err := l.OnFinish(context.Background(), &pluginv1.FinishRequest{Lease: lease, Reason: "canceled"}); err != nil {
		t.Fatalf("OnFinish(%s): %v", lease.GetId(), err)
	}
}

func forEachBackend(t *testing.T, fn func(t *testing.T, store backend)) {
	t.Helper()
	t.Run("memory", func(t *testing.T) {
		fn(t, newMemoryBackend())
	})
	t.Run("redis", func(t *testing.T) {
		store, _ := startIsolatedRedis(t)
		fn(t, store)
	})
}

// TestRenewalExtendsSharedLease reproduces the original bug: RenewLease used to
// only rewrite the returned timestamp while the shared TTL kept expiring. A
// renewal before the original expiry must keep B rejected past that point.
func TestRenewalExtendsSharedLease(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store backend) {
		a, b := newLeasePair(t, store, 10, 1, 900)
		first := admitMust(t, a, "A", "alice").GetLease()
		before := first.GetExpiresUnixMs()
		time.Sleep(500 * time.Millisecond)
		renewed := renew(t, b, first)
		if renewed.GetId() != first.GetId() || renewed.GetExpiresUnixMs() <= before {
			t.Fatalf("renew did not extend lease: before=%d renewed=%v", before, renewed)
		}
		// Past the original 900ms expiry, but inside the renewed window.
		time.Sleep(500 * time.Millisecond)
		if got := admitMust(t, b, "B", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("renewed lease lost its slot: %v", got)
		}
		// A forged identity must not extend an active lease.
		forged := &pluginv1.Lease{
			Id: renewed.GetId() + "-forged", Scope: renewed.GetScope(),
			ResourceId: renewed.GetResourceId(), IdempotencyKey: renewed.GetIdempotencyKey(),
			ExpiresUnixMs: renewed.GetExpiresUnixMs(),
		}
		if _, err := a.RenewLease(context.Background(), &pluginv1.LeaseRequest{Lease: forged}); status.Code(err) != codes.NotFound {
			t.Fatalf("forged renewal must be rejected: %v", err)
		}
		release(t, a, renewed)
		if got := admitMust(t, b, "B", "alice"); got.GetLease() == nil {
			t.Fatalf("release did not reclaim slot: %v", got)
		}
		if got := admitMust(t, a, "C", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("C must be rejected while B holds the slot: %v", got)
		}
	})
}

// TestExpiredLeaseCannotBeRevived ensures an expired lease cannot be renewed
// back to life and cannot decrement a successor lease on delayed release.
func TestExpiredLeaseCannotBeRevived(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store backend) {
		a, b := newLeasePair(t, store, 10, 1, 120)
		first := admitMust(t, a, "A", "alice").GetLease()
		time.Sleep(200 * time.Millisecond)
		if _, err := a.RenewLease(context.Background(), &pluginv1.LeaseRequest{Lease: first}); status.Code(err) != codes.NotFound {
			t.Fatalf("expired renewal must fail: %v", err)
		}
		second := admitMust(t, b, "B", "alice").GetLease()
		if second == nil || second.GetId() == first.GetId() {
			t.Fatalf("expired lease must not be revived: %v", second)
		}
		if got := admitMust(t, a, "C", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("C must be rejected: %v", got)
		}
		// Delayed release of the expired A must be idempotent and not free B.
		release(t, a, first)
		release(t, b, first)
		if got := admitMust(t, a, "C", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("stale release decremented B's slot: %v", got)
		}
		release(t, b, second)
		if got := admitMust(t, a, "C", "alice"); got.GetLease() == nil {
			t.Fatalf("C must succeed after B releases: %v", got)
		}
	})
}

// TestReplayReleaseDoesNotStealSlot reproduces the original bug: a replay used
// to mint a fresh lease ID, so releasing the replay decremented concurrent
// again while the original lease was still active.
func TestReplayReleaseDoesNotStealSlot(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store backend) {
		a, b := newLeasePair(t, store, 10, 1, 5000)
		first := admitMust(t, a, "A", "alice").GetLease()
		replay := admitMust(t, b, "A", "alice").GetLease()
		if replay == nil || replay.GetId() != first.GetId() {
			t.Fatalf("replay changed lease identity: first=%v replay=%v", first, replay)
		}
		if got := admitMust(t, b, "B", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("replay consumed an extra slot: %v", got)
		}
		// Releasing either copy frees the single slot exactly once.
		release(t, a, replay)
		release(t, b, first)
		finish(t, a, first)
		bLease := admitMust(t, b, "B", "alice").GetLease()
		if bLease == nil {
			t.Fatal("B must be admitted after A releases")
		}
		// A duplicated or delayed release after B takes the slot must not
		// decrement B's slot, so C is still rejected.
		release(t, a, first)
		release(t, b, replay)
		if got := admitMust(t, a, "C", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("duplicate/delayed release freed B's slot: %v", got)
		}
		// Renewing a released lease must fail and must not affect B.
		if _, err := a.RenewLease(context.Background(), &pluginv1.LeaseRequest{Lease: first}); status.Code(err) != codes.NotFound {
			t.Fatalf("released lease must not be renewable: %v", err)
		}
		if got := admitMust(t, a, "C", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("failed renewal affected B's slot: %v", got)
		}
		finish(t, b, bLease)
		if got := admitMust(t, a, "C", "alice"); got.GetLease() == nil {
			t.Fatalf("C must be admitted after B finishes: %v", got)
		}
	})
}

// TestNormalExpiryAndRelease checks ordinary TTL expiry, release and RPM
// accounting (releasing a lease never refunds RPM).
func TestNormalExpiryAndRelease(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store backend) {
		a, b := newLeasePair(t, store, 4, 1, 120)
		first := admitMust(t, a, "A", "alice").GetLease()
		time.Sleep(200 * time.Millisecond)
		second := admitMust(t, b, "B", "alice").GetLease()
		if second == nil || second.GetId() == first.GetId() {
			t.Fatalf("normal expiry did not reclaim slot: %v", second)
		}
		if got := admitMust(t, a, "C", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("C must be rejected: %v", got)
		}
		release(t, b, second)
		third := admitMust(t, a, "C", "alice").GetLease()
		if third == nil {
			t.Fatal("C must be admitted after release")
		}
		if got := admitMust(t, b, "D", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("D must be rejected: %v", got)
		}
		release(t, a, third)
		fourth := admitMust(t, b, "D", "alice").GetLease()
		if fourth == nil {
			t.Fatal("D must be admitted after release")
		}
		release(t, b, fourth)
		if got := admitMust(t, a, "E", "alice"); got.GetRejectCode() != "rpm_exceeded" {
			t.Fatalf("release must not refund RPM: %v", got)
		}
	})
}

// TestConcurrentAdmissionContention verifies a single atomic winner when many
// callers race across two limiter instances for one slot.
func TestConcurrentAdmissionContention(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store backend) {
		a, b := newLeasePair(t, store, 100, 1, 5000)
		var winners atomic.Int32
		var wg sync.WaitGroup
		for i := range 16 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				l := []*limiter{a, b}[i%2]
				got, err := admit(l, fmt.Sprintf("k-%d", i), "race")
				if err != nil {
					t.Error(err)
					return
				}
				if got.GetLease() != nil {
					winners.Add(1)
				} else if got.GetRejectCode() != "concurrent_exceeded" {
					t.Errorf("unexpected rejection: %v", got)
				}
			}()
		}
		wg.Wait()
		if winners.Load() != 1 {
			t.Fatalf("winners=%d, want 1", winners.Load())
		}
	})
}

// TestReplayAndRenewNeverShortenExpiry reproduces the cross-instance replay
// case (3000ms -> 100ms, then 200ms later B must still be blocked), and checks
// that renewing from a short-TTL instance never shortens the active lease.
func TestReplayAndRenewNeverShortenExpiry(t *testing.T) {
	forEachBackend(t, func(t *testing.T, store backend) {
		a, b := newLeasePair(t, store, 100, 1, 3000)
		b.cfg.LeaseTTLMS = 100
		first := admitMust(t, a, "A", "alice").GetLease()
		replay := admitMust(t, b, "A", "alice").GetLease()
		if replay.GetId() != first.GetId() {
			t.Fatalf("replay changed lease identity: %v vs %v", first, replay)
		}
		if replay.GetExpiresUnixMs() < first.GetExpiresUnixMs() {
			t.Fatalf("replay shortened expiry: %d -> %d", first.GetExpiresUnixMs(), replay.GetExpiresUnixMs())
		}
		time.Sleep(200 * time.Millisecond)
		if got := admitMust(t, b, "B", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("replay shortened A's promised lease: %v", got)
		}
		renewed := renew(t, b, replay)
		if renewed.GetExpiresUnixMs() < first.GetExpiresUnixMs() {
			t.Fatalf("renew shortened expiry: %d -> %d", first.GetExpiresUnixMs(), renewed.GetExpiresUnixMs())
		}
		time.Sleep(200 * time.Millisecond)
		if got := admitMust(t, a, "B", "alice"); got.GetRejectCode() != "concurrent_exceeded" {
			t.Fatalf("renew shortened A's promised lease: %v", got)
		}
		// After the original 3000ms expiry, the slot is reclaimed normally.
		time.Sleep(2700 * time.Millisecond)
		if _, err := a.RenewLease(context.Background(), &pluginv1.LeaseRequest{Lease: first}); status.Code(err) != codes.NotFound {
			t.Fatalf("expired lease must not be renewable: %v", err)
		}
		if got := admitMust(t, b, "B", "alice"); got.GetLease() == nil {
			t.Fatalf("expired lease was not reclaimed: %v", got)
		}
	})
}
