package quota_test

import (
	"context"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/quota"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestRequestQuotaLeaseLifecycle(t *testing.T) {
	t.Parallel()
	now := time.Now()
	factory := quota.Factory{Clock: func() time.Time { return now }}
	inst, err := factory.Create(context.Background(), []byte(`{"maxConcurrent":1,"ttlSeconds":60}`))
	if err != nil {
		t.Fatal(err)
	}
	admit := inst.(plugin.RequestAdmittor)
	res, err := admit.RequestAdmit(context.Background(), plugin.RequestAdmitInput{
		Subject: meta.Subject{ID: "u"}, IdempotencyKey: "k1",
	})
	if err != nil || res.Lease == nil {
		t.Fatalf("%+v %v", res, err)
	}
	now = now.Add(30 * time.Second)
	renewed, err := admit.RenewLease(context.Background(), *res.Lease, "k1/renew/1")
	if err != nil || !renewed.ExpiresAt.After(res.Lease.ExpiresAt) {
		t.Fatalf("renew: %+v %v", renewed, err)
	}
	now = now.Add(time.Second)
	repeat, err := admit.RenewLease(context.Background(), *res.Lease, "k1/renew/1")
	if err != nil || !repeat.ExpiresAt.Equal(renewed.ExpiresAt) {
		t.Fatalf("renew retry changed expiration: %+v %v", repeat, err)
	}
	if err := admit.ReleaseLease(context.Background(), renewed, "k1/release"); err != nil {
		t.Fatal(err)
	}
	again, err := admit.RequestAdmit(context.Background(), plugin.RequestAdmitInput{
		Subject: meta.Subject{ID: "u"}, IdempotencyKey: "k2",
	})
	if err != nil || again.Lease == nil {
		t.Fatalf("%+v %v", again, err)
	}
}
