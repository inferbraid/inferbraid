package failover_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/failover"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/quota"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestFailoverOrderAndRetryOn(t *testing.T) {
	t.Parallel()
	inst, err := failover.Factory{}.Create(context.Background(), []byte(`{
		"order":["pool-a","pool-b","pool-zero"],
		"retryOn":["upstream_not_sent"],
		"maxAttempts":3
	}`))
	if err != nil {
		t.Fatal(err)
	}
	fo := inst.(plugin.L1FailOverer)
	res, err := fo.Failover(context.Background(), plugin.FailoverInput{
		FailedPoolID: "pool-a",
		FailureKind:  "upstream_not_sent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.NextPoolID != "pool-b" {
		t.Fatalf("got %q", res.NextPoolID)
	}
	// weight:0 pool is reachable only via explicit failover order.
	res, err = fo.Failover(context.Background(), plugin.FailoverInput{
		FailedPoolID: "pool-b",
		FailureKind:  "upstream_not_sent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.NextPoolID != "pool-zero" {
		t.Fatalf("got %q want pool-zero", res.NextPoolID)
	}
	res, err = fo.Failover(context.Background(), plugin.FailoverInput{
		FailedPoolID: "pool-a",
		FailureKind:  "upstream_sent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.NextPoolID != "" {
		t.Fatal("non-retryable failure must not failover")
	}
}

func TestFailoverNeverRepeatsFailedPoolAtOrderHead(t *testing.T) {
	t.Parallel()
	inst, err := failover.Factory{}.Create(context.Background(), []byte(`{
		"order":["pool-a","pool-c","pool-b"],"retryOn":["*"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.L1FailOverer).Failover(context.Background(), plugin.FailoverInput{
		FailedPoolID: "pool-a",
		FailureKind:  "transport_failed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.NextPoolID != "pool-c" {
		t.Fatalf("next pool = %q, want pool-c", res.NextPoolID)
	}
}

func TestFailoverDoesNotDoubleChargeRequestQuota(t *testing.T) {
	t.Parallel()
	q, err := quota.Factory{}.Create(context.Background(), []byte(`{"maxConcurrent":1}`))
	if err != nil {
		t.Fatal(err)
	}
	admit := q.(plugin.RequestAdmittor)
	first, err := admit.RequestAdmit(context.Background(), plugin.RequestAdmitInput{
		Subject:        meta.Subject{ID: "u1"},
		IdempotencyKey: "req-1",
	})
	if err != nil || first.Lease == nil {
		t.Fatalf("admit failed: %+v %v", first, err)
	}
	// Same request key during failover must reuse the lease (no double charge).
	again, err := admit.RequestAdmit(context.Background(), plugin.RequestAdmitInput{
		Subject:        meta.Subject{ID: "u1"},
		IdempotencyKey: "req-1",
	})
	if err != nil || again.Lease == nil {
		t.Fatalf("re-admit failed: %+v %v", again, err)
	}
	if again.Lease.ID != first.Lease.ID {
		t.Fatalf("idempotent admit must return same lease: %s vs %s", again.Lease.ID, first.Lease.ID)
	}
	// A different request is rejected while the first lease is held.
	blocked, err := admit.RequestAdmit(context.Background(), plugin.RequestAdmitInput{
		Subject:        meta.Subject{ID: "u2"},
		IdempotencyKey: "req-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !blocked.NoCapacity {
		t.Fatalf("expected capacity block, got %+v", blocked)
	}

	fo, err := failover.Factory{}.Create(context.Background(), []byte(`{
		"order":["pool-a","pool-b"],"retryOn":["upstream_not_sent"],"maxAttempts":2
	}`))
	if err != nil {
		t.Fatal(err)
	}
	next, err := fo.(plugin.L1FailOverer).Failover(context.Background(), plugin.FailoverInput{
		FailedPoolID: "pool-a",
		FailureKind:  "upstream_not_sent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if next.NextPoolID != "pool-b" {
		t.Fatalf("got %q", next.NextPoolID)
	}
	// Failover itself never releases or re-admits request quota.
	if _, ok := fo.(plugin.RequestAdmittor); ok {
		t.Fatal("failover must not implement request admit")
	}
}
