package discovery

import (
	"encoding/json"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

type fixedClock struct {
	now time.Time
}

func (c *fixedClock) Now() time.Time { return c.now }

func TestViewResolverEndpointsAndRecheck(t *testing.T) {
	t.Parallel()

	clk := &fixedClock{now: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	view := NewView(clk, 30*time.Second)
	view.BeginSession("sess-1")
	resolver := ViewResolver{View: view, Mode: Strict}
	pool := planv1.BackendPool{
		ID:                 "dyn-pool",
		Namespace:          "default",
		UID:                "pool-1",
		Kind:               "self_hosted",
		DiscoveryBindingID: "binding-1",
	}
	scope := syncv1.StreamScope{
		Kind:         syncv1.StreamEndpoints,
		ReleaseGroup: "default",
		PoolUID:      pool.UID,
		BindingID:    pool.DiscoveryBindingID,
	}

	// Missing binding fails closed.
	if _, err := resolver.EndpointsForPool("default", pool); err == nil {
		t.Fatal("expected error for missing binding")
	}

	payload, err := json.Marshal(struct {
		Endpoints []Endpoint `json:"endpoints"`
	}{
		Endpoints: []Endpoint{
			{ID: "pod-a", Generation: "1", Address: "http://10.0.0.1:8000"},
			{ID: "pod-bad", Generation: "1", Address: "http://user@10.0.0.2:8000"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	digest := Digest(payload)

	if _, err := view.ApplySnapshot(syncv1.Snapshot{
		Scope:             scope,
		Baseline:          "1",
		Version:           "1",
		Digest:            digest,
		Payload:           payload,
		SessionGeneration: "sess-1",
	}); err != nil {
		t.Fatalf("ApplySnapshot failed: %v", err)
	}
	req, err := view.BeginRefresh(scope, "refresh-1")
	if err != nil {
		t.Fatalf("BeginRefresh failed: %v", err)
	}
	if err := view.ApplyRefresh(syncv1.RefreshResult{
		RefreshID:         req.RefreshID,
		Scope:             scope,
		SessionGeneration: "sess-1",
		Version:           "1",
		Digest:            digest,
	}); err != nil {
		t.Fatalf("ApplyRefresh failed: %v", err)
	}

	eps, err := resolver.EndpointsForPool("default", pool)
	if err != nil {
		t.Fatalf("EndpointsForPool failed: %v", err)
	}
	if len(eps) != 1 || eps[0].ID != "pod-a" || eps[0].Address != "http://10.0.0.1:8000" {
		t.Fatalf("expected only valid eligible endpoint pod-a, got %+v", eps)
	}

	// Recheck succeeds for valid endpoint and fails on mismatch or invalid address.
	if !resolver.RecheckPoolEndpoint("default", pool, "pod-a", "1", "http://10.0.0.1:8000") {
		t.Fatal("RecheckPoolEndpoint(pod-a) returned false, want true")
	}
	if resolver.RecheckPoolEndpoint("default", pool, "pod-bad", "1", "http://user@10.0.0.2:8000") {
		t.Fatal("RecheckPoolEndpoint must reject invalid userinfo address")
	}
	if resolver.RecheckPoolEndpoint("default", pool, "pod-a", "2", "http://10.0.0.1:8000") {
		t.Fatal("RecheckPoolEndpoint must reject generation mismatch")
	}

	// Advance clock past maxAge -> Strict mode fails closed.
	clk.now = clk.now.Add(31 * time.Second)
	if _, err := resolver.EndpointsForPool("default", pool); err == nil {
		t.Fatal("expected Strict resolver to fail closed on stale inventory")
	}
	if resolver.RecheckPoolEndpoint("default", pool, "pod-a", "1", "http://10.0.0.1:8000") {
		t.Fatal("expected RecheckPoolEndpoint to fail closed on stale inventory")
	}
}
