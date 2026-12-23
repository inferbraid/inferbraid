package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

func TestSharedRedisLease(t *testing.T) {
	store, stop := startIsolatedRedis(t)
	a, b := testLimiter(2, 1), testLimiter(2, 1)
	a.store, b.store = store, store
	a.cfg.LeaseTTLMS = 700
	b.cfg.LeaseTTLMS = 700
	first, err := admit(a, "one", "alice")
	if err != nil || first.GetLease() == nil {
		t.Fatal(first, err)
	}
	replay, err := admit(b, "one", "alice")
	if err != nil || first.GetLease().GetId() != replay.GetLease().GetId() {
		t.Fatal(replay, err)
	}
	req := &pluginv1.LeaseRequest{Lease: first.GetLease()}
	time.Sleep(420 * time.Millisecond)
	if _, err := a.RenewLease(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	time.Sleep(420 * time.Millisecond)
	if got, err := admit(b, "two", "alice"); err != nil || got.GetRejectCode() != "concurrent_exceeded" {
		t.Fatalf("renewed lease was lost: %v %v", got, err)
	}
	if _, err := b.OnFinish(t.Context(), &pluginv1.FinishRequest{Lease: replay.GetLease(), Reason: "canceled"}); err != nil {
		t.Fatal(err)
	}
	second, err := admit(b, "two", "alice")
	if err != nil || second.GetLease() == nil {
		t.Fatal(second, err)
	}
	if _, err := a.ReleaseLease(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ReleaseLease(t.Context(), &pluginv1.LeaseRequest{Lease: second.GetLease()}); err != nil {
		t.Fatal(err)
	}
	if got, err := admit(a, "three", "alice"); err != nil || got.GetRejectCode() != "rpm_exceeded" {
		t.Fatal(got, err)
	}
	stop()
	if _, err := admit(a, "four", "alice"); status.Code(err) != codes.Unavailable {
		t.Fatalf("store outage: %v", err)
	}
}

func TestRedisContentionAndExpiry(t *testing.T) {
	store, _ := startIsolatedRedis(t)
	a, b := testLimiter(100, 1), testLimiter(100, 1)
	a.store, b.store = store, store
	var winners atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			l := []*limiter{a, b}[i%2]
			got, err := admit(l, string(rune('a'+i)), "race")
			if err != nil {
				t.Error(err)
				return
			}
			if got.GetLease() != nil {
				winners.Add(1)
			} else if got.GetRejectCode() != "concurrent_exceeded" {
				t.Error(got)
			}
		})
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("winners=%d", winners.Load())
	}
	a.cfg.LeaseTTLMS = 50
	old, err := admit(a, "same", "expiry")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	fresh, err := admit(b, "same", "expiry")
	if err != nil || fresh.GetLease() == nil || fresh.GetLease().GetId() == old.GetLease().GetId() {
		t.Fatal(fresh, err)
	}
	req := &pluginv1.LeaseRequest{Lease: old.GetLease()}
	if _, err := a.RenewLease(t.Context(), req); status.Code(err) != codes.NotFound {
		t.Fatal(err)
	}
	if _, err := a.ReleaseLease(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if got, err := admit(a, "different", "expiry"); err != nil || !got.GetRejected() {
		t.Fatal(got, err)
	}
}

func TestMountNamespaceBinding(t *testing.T) {
	l := testLimiter(2, 1)
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{`{"namespace":"team-a","maxRpm":2,"maxConcurrent":1}`, true},
		{`{"namespace":"other","maxRpm":2,"maxConcurrent":1}`, false},
	} {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("inferbraid-mount-namespace", "team-a"))
		got, err := l.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{Config: []byte(tc.raw)})
		wrong := metadata.NewIncomingContext(ctx, metadata.Pairs("inferbraid-mount-namespace", "other"))
		bad, _ := l.ValidateConfig(wrong, &pluginv1.ValidateConfigRequest{Config: []byte(tc.raw)})
		missing, _ := l.ValidateConfig(t.Context(), &pluginv1.ValidateConfigRequest{Config: []byte(tc.raw)})
		if err != nil || got.GetOk() != tc.want || bad.GetOk() || missing.GetOk() {
			t.Fatal(got, err)
		}
	}
}

func TestRedisRejectsPolicyDrift(t *testing.T) {
	store, _ := startIsolatedRedis(t)
	a, b := newLeasePair(t, store, 2, 1, 5000)
	first := admitMust(t, a, "one", "alice").GetLease()
	b.cfg.MaxConcurrent = 2
	if _, err := admit(b, "two", "alice"); status.Code(err) != codes.Unavailable {
		t.Fatal(err)
	}
	release(t, a, first)
	b.cfg.MaxConcurrent = 1
	b.cfg.MaxRPM = 3
	if _, err := admit(b, "two", "alice"); status.Code(err) != codes.Unavailable {
		t.Fatal(err)
	}
	if got := admitMust(t, a, "two", "alice"); got.GetLease() == nil {
		t.Fatal(got)
	}
}
