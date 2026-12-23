package main

import (
	"context"
	"testing"

	"google.golang.org/grpc/metadata"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

func testLimiter(maxRPM, maxConcurrent int) *limiter {
	return &limiter{
		cfg:   config{Namespace: "team-a", MaxRPM: maxRPM, MaxConcurrent: maxConcurrent, LeaseTTLMS: defaultTTL.Milliseconds()},
		store: newMemoryBackend(),
	}
}

func admit(in *limiter, key, subject string) (*pluginv1.AdmitResponse, error) {
	return in.RequestAdmit(context.Background(), &pluginv1.AdmitRequest{
		IdempotencyKey: key, Subject: &pluginv1.Subject{Id: subject, AuthDomain: "issuer"},
		Call: &pluginv1.CallContext{Mode: "live"},
	})
}

func TestConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		raw   string
		valid bool
	}{
		{name: "valid", raw: `{"namespace":"team-a","maxRpm":60,"maxConcurrent":1}`, valid: true},
		{name: "missing limits", raw: `{"namespace":"team-a"}`},
		{name: "unknown field", raw: `{"namespace":"team-a","maxRpm":1,"maxConcurrent":1,"bogus":2}`},
		{name: "zero TTL", raw: `{"maxRpm":1,"maxConcurrent":1,"leaseTtlMs":0}`},
		{name: "oversized TTL", raw: `{"maxRpm":1,"maxConcurrent":1,"leaseTtlMs":86400001}`},
		{name: "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseConfig([]byte(tc.raw))
			if tc.valid && err != nil {
				t.Fatalf("parseConfig(%q): %v", tc.raw, err)
			}
			if !tc.valid && err == nil {
				t.Fatalf("parseConfig(%q) should fail", tc.raw)
			}
		})
	}
}

func TestConcurrentLimitAndReclaim(t *testing.T) {
	l := testLimiter(100, 1) // concurrency = 1
	first, err := admit(l, "req-1", "alice")
	if err != nil || first.GetLease() == nil || first.GetRejected() {
		t.Fatalf("first admit = %v, %v", first, err)
	}
	second, err := admit(l, "req-2", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !second.GetRejected() || !second.GetNoCapacity() || second.GetRejectCode() != "concurrent_exceeded" {
		t.Fatalf("second admit must be capacity-rejected: %v", second)
	}
	// Cancel/finish the first stream: the slot must be reclaimed.
	if _, err := l.OnFinish(context.Background(), &pluginv1.FinishRequest{
		Lease: first.GetLease(), Reason: "canceled",
	}); err != nil {
		t.Fatal(err)
	}
	third, err := admit(l, "req-3", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if third.GetLease() == nil || third.GetRejected() {
		t.Fatalf("third admit after release should succeed: %v", third)
	}
}

func TestRPMLimitAndIdempotency(t *testing.T) {
	l := testLimiter(2, 10) // rpm = 2
	first, err := admit(l, "req-1", "bob")
	if err != nil || first.GetLease() == nil {
		t.Fatalf("admit 1 = %v, %v", first, err)
	}
	if got, err := admit(l, "req-2", "bob"); err != nil || got.GetLease() == nil {
		t.Fatalf("admit 2 = %v, %v", got, err)
	}
	third, err := admit(l, "req-3", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if !third.GetRejected() || third.GetRejectCode() != "rpm_exceeded" {
		t.Fatalf("third admit must be RPM-rejected: %v", third)
	}
	// Idempotent replay of the first key reuses its lease and does not consume
	// another RPM slot.
	replay, err := admit(l, "req-1", "bob")
	if err != nil {
		t.Fatal(err)
	}
	if replay.GetLease() == nil || replay.GetLease().GetId() != first.GetLease().GetId() {
		t.Fatalf("idempotent replay changed lease identity: %v", replay)
	}
}

func TestNamespaceIsolation(t *testing.T) {
	l := testLimiter(100, 1)
	if _, err := admit(l, "req-1", "alice"); err != nil {
		t.Fatal(err)
	}
	// Another namespace (different limiter config) has its own counters.
	other := &limiter{
		cfg:   config{Namespace: "team-b", MaxRPM: 100, MaxConcurrent: 1, LeaseTTLMS: defaultTTL.Milliseconds()},
		store: newMemoryBackend(),
	}
	got, err := other.RequestAdmit(context.Background(), &pluginv1.AdmitRequest{
		IdempotencyKey: "req-1", Subject: &pluginv1.Subject{Id: "alice"}, Call: &pluginv1.CallContext{Mode: "live"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetLease() == nil || got.GetRejected() {
		t.Fatalf("subject must be isolated per namespace: %v", got)
	}
}

func TestReadOnlyDoesNotConsumeQuota(t *testing.T) {
	l := testLimiter(1, 1)
	for _, mode := range []string{"shadow", "explain"} {
		got, err := l.RequestAdmit(context.Background(), &pluginv1.AdmitRequest{
			IdempotencyKey: "diag-" + mode, Subject: &pluginv1.Subject{Id: "alice"},
			Call: &pluginv1.CallContext{Mode: mode},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got.GetRejected() || got.GetLease() != nil {
			t.Fatalf("read-only mode %s consumed quota: %v", mode, got)
		}
	}
	live, err := admit(l, "live-1", "alice")
	if err != nil || live.GetLease() == nil {
		t.Fatalf("live admission after diagnostics should succeed: %v, %v", live, err)
	}
}

func TestDescribe(t *testing.T) {
	got, err := (&limiter{}).Describe(context.Background(), &pluginv1.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetName() != "redis-rate-limit" || got.GetCategory() != "l1" ||
		got.GetContractVersion() != contract || got.GetImplementationId() != implID ||
		len(got.GetStages()) != 4 {
		t.Fatalf("describe = %v", got)
	}
}

func TestMountPolicyMustMatchProcess(t *testing.T) {
	l := testLimiter(4, 4)
	l.cfg.Namespace = "team-a"
	l.cfg.LeaseTTLMS = 3000
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{name: "exact match", raw: `{"namespace":"team-a","maxRpm":4,"maxConcurrent":4,"leaseTtlMs":3000}`, want: true},
		{name: "default ttl match", raw: `{"namespace":"team-a","maxRpm":4,"maxConcurrent":4}`, want: false},
		{name: "empty config", raw: ``},
		{name: "empty object", raw: `{}`},
		{name: "namespace mismatch", raw: `{"namespace":"other","maxRpm":4,"maxConcurrent":4,"leaseTtlMs":3000}`},
		{name: "process 4 mount 1", raw: `{"namespace":"team-a","maxRpm":4,"maxConcurrent":1,"leaseTtlMs":3000}`},
		{name: "rpm mismatch", raw: `{"namespace":"team-a","maxRpm":1,"maxConcurrent":4,"leaseTtlMs":3000}`},
		{name: "ttl mismatch", raw: `{"namespace":"team-a","maxRpm":4,"maxConcurrent":4,"leaseTtlMs":100}`},
		{name: "redis in mount", raw: `{"redis":"127.0.0.1:6379","namespace":"team-a","maxRpm":4,"maxConcurrent":4,"leaseTtlMs":3000}`},
		{name: "unknown field", raw: `{"namespace":"team-a","maxRpm":4,"maxConcurrent":4,"leaseTtlMs":3000,"bogus":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs("inferbraid-mount-namespace", l.cfg.Namespace))
			got, err := l.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{Config: []byte(tc.raw)})
			if err != nil || got.GetOk() != tc.want {
				t.Fatalf("ValidateConfig(%q) = %v, %v; want ok=%t", tc.raw, got, err, tc.want)
			}
		})
	}
}
