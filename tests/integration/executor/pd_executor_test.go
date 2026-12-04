package executor_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/pdexec"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestPDHandoffOrderRolePoolScopeAndReverseRelease(t *testing.T) {
	t.Parallel()

	cluster := newMockPDCluster()
	t.Cleanup(cluster.Close)

	transport := &hostPDTransport{
		client: &http.Client{Timeout: 5 * time.Second},
		endpoints: map[string]endpointBinding{
			"ep-prefill": {URL: cluster.Prefill.URL, Generation: "gen-p", PoolID: "pool-pd", Role: plans.RolePrefill},
			"ep-decode":  {URL: cluster.Decode.URL, Generation: "gen-d", PoolID: "pool-pd", Role: plans.RoleDecode},
		},
	}

	inst, err := (pdexec.Factory{Transport: transport}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })
	exec := inst.(interface {
		ExecuteValidated(context.Context, pdexec.ValidatedInput) (pdexec.Result, error)
	})

	plan := plans.PrefillDecodeV1{
		SchemaVersion: plans.PlanPrefillDecodeV1,
		PoolID:        "pool-pd",
		Prefill:       plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "ep-prefill", Generation: "gen-p"},
		Decode:        plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "ep-decode", Generation: "gen-d"},
		Handoff:       plans.HandoffSpec{EngineProtocol: plans.EngineMockPDV1},
	}
	granted := plans.GrantedPool{
		PoolID: "pool-pd",
		Endpoints: map[string]string{
			"ep-prefill": "gen-p",
			"ep-decode":  "gen-d",
		},
	}

	res, err := exec.ExecuteValidated(context.Background(), pdexec.ValidatedInput{
		Plan:      plan,
		Granted:   granted,
		AttemptID: "attempt-1",
		Body:      []byte(`{"prompt":"hello"}`),
		Headers:   map[string]string{"Authorization": "Bearer caller-must-not-forward"},
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if res.StatusCode != 200 {
		t.Fatalf("status=%d body=%s", res.StatusCode, res.Body)
	}
	if !strings.Contains(string(res.Body), `"decode"`) {
		t.Fatalf("decode body missing: %s", res.Body)
	}
	if res.Headers["Content-Type"] != "text/event-stream" {
		t.Fatalf("want SSE content type, got %q", res.Headers["Content-Type"])
	}

	steps, releases := transport.snapshotOrders()
	if strings.Join(steps, ",") != "prefill,decode" {
		t.Fatalf("handoff order = %v", steps)
	}
	if strings.Join(releases, ",") != "decode,prefill" {
		t.Fatalf("release order = %v (want reverse)", releases)
	}
	if cluster.prefillHits.Load() != 1 || cluster.decodeHits.Load() != 1 {
		t.Fatalf("hits prefill=%d decode=%d", cluster.prefillHits.Load(), cluster.decodeHits.Load())
	}

	// Cross-pool plan must be rejected before any dial.
	bad := plan
	bad.PoolID = "other-pool"
	_, err = exec.ExecuteValidated(context.Background(), pdexec.ValidatedInput{Plan: bad, Granted: granted})
	if err == nil {
		t.Fatal("expected pool scope rejection")
	}
	if cluster.prefillHits.Load() != 1 {
		t.Fatalf("cross-pool must not dial prefill again; hits=%d", cluster.prefillHits.Load())
	}
}

func TestPDPartialFailureNoDuplicateDecodeAndNotNotSent(t *testing.T) {
	t.Parallel()

	cluster := newMockPDCluster()
	t.Cleanup(cluster.Close)
	cluster.mu.Lock()
	cluster.failPrefill = true
	cluster.mu.Unlock()

	transport := &hostPDTransport{
		client: &http.Client{Timeout: 5 * time.Second},
		endpoints: map[string]endpointBinding{
			"ep-prefill": {URL: cluster.Prefill.URL, Generation: "gen-p", PoolID: "pool-pd", Role: plans.RolePrefill},
			"ep-decode":  {URL: cluster.Decode.URL, Generation: "gen-d", PoolID: "pool-pd", Role: plans.RoleDecode},
		},
	}
	inst, err := (pdexec.Factory{Transport: transport}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	exec := inst.(interface {
		ExecuteValidated(context.Context, pdexec.ValidatedInput) (pdexec.Result, error)
	})

	res, err := exec.ExecuteValidated(context.Background(), pdexec.ValidatedInput{
		Plan: plans.PrefillDecodeV1{
			SchemaVersion: plans.PlanPrefillDecodeV1,
			PoolID:        "pool-pd",
			Prefill:       plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "ep-prefill", Generation: "gen-p"},
			Decode:        plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "ep-decode", Generation: "gen-d"},
			Handoff:       plans.HandoffSpec{EngineProtocol: plans.EngineMockPDV1},
		},
		Granted: plans.GrantedPool{
			PoolID: "pool-pd",
			Endpoints: map[string]string{
				"ep-prefill": "gen-p",
				"ep-decode":  "gen-d",
			},
		},
		Body: []byte(`{"prompt":"x"}`),
	})
	if err == nil {
		t.Fatal("expected prefill failure")
	}
	if cluster.decodeHits.Load() != 0 {
		t.Fatalf("decode must not execute after prefill failure; hits=%d", cluster.decodeHits.Load())
	}
	if res.SendEvidence.State == plugin.SendStateNotSent || res.SendEvidence.AllStepsNotSent {
		t.Fatalf("partial send must not report overall not_sent: %+v", res.SendEvidence)
	}
	_, releases := transport.snapshotOrders()
	if strings.Join(releases, ",") != "decode,prefill" {
		t.Fatalf("release order = %v", releases)
	}
}

func TestPDCancelBeforeDecodeCleansReservations(t *testing.T) {
	t.Parallel()

	cluster := newMockPDCluster()
	t.Cleanup(cluster.Close)

	transport := &hostPDTransport{
		client: &http.Client{Timeout: 5 * time.Second},
		endpoints: map[string]endpointBinding{
			"ep-prefill": {URL: cluster.Prefill.URL, Generation: "gen-p", PoolID: "pool-pd", Role: plans.RolePrefill},
			"ep-decode":  {URL: cluster.Decode.URL, Generation: "gen-d", PoolID: "pool-pd", Role: plans.RoleDecode},
		},
	}
	inst, err := (pdexec.Factory{Transport: transport}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	exec := inst.(interface {
		ExecuteValidated(context.Context, pdexec.ValidatedInput) (pdexec.Result, error)
	})

	ctx, cancel := context.WithCancel(context.Background())
	// Cancel immediately after starting; prefill may still complete, decode must observe cancel.
	cancel()

	res, err := exec.ExecuteValidated(ctx, pdexec.ValidatedInput{
		Plan: plans.PrefillDecodeV1{
			SchemaVersion: plans.PlanPrefillDecodeV1,
			PoolID:        "pool-pd",
			Prefill:       plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "ep-prefill", Generation: "gen-p"},
			Decode:        plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "ep-decode", Generation: "gen-d"},
			Handoff:       plans.HandoffSpec{EngineProtocol: plans.EngineMockPDV1},
		},
		Granted: plans.GrantedPool{
			PoolID: "pool-pd",
			Endpoints: map[string]string{
				"ep-prefill": "gen-p",
				"ep-decode":  "gen-d",
			},
		},
		Body: []byte(`{"prompt":"cancel"}`),
	})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	_, releases := transport.snapshotOrders()
	if len(releases) == 0 {
		t.Fatal("expected reservation cleanup on cancel")
	}
	if res.SendEvidence.State == plugin.SendStateNotSent && cluster.prefillHits.Load() > 0 {
		t.Fatalf("prefill may have sent; overall not_sent forbidden: %+v", res.SendEvidence)
	}
}

func TestUnregisteredPlanRejectedAtWarmupHook(t *testing.T) {
	t.Parallel()

	empty := plans.NewRegistry()
	if err := pdexec.WarmupRejectUnregistered(empty, plans.PlanPrefillDecodeV1); err == nil {
		t.Fatal("expected unregistered plan rejection")
	}

	reg := plans.NewRegistry()
	if err := builtin.RegisterDefaultPlanTypes(reg); err != nil {
		t.Fatal(err)
	}
	if err := reg.Require(plans.PlanPrefillDecodeV1); err != nil {
		t.Fatal(err)
	}
	if err := reg.Require("unknown-plan/v1"); err == nil {
		t.Fatal("expected unknown plan rejection")
	}

	pluginReg := registry.New()
	if err := builtin.RegisterAll(pluginReg); err != nil {
		t.Fatal(err)
	}
	if _, ok := pluginReg.Get("pdexec@builtin"); !ok {
		t.Fatal("pdexec must be registered")
	}
}

func TestReferenceEngineNoteDoesNotClaimProduction(t *testing.T) {
	t.Parallel()

	reg := plans.DefaultRegistry()
	entry, ok := reg.Lookup(plans.PlanPrefillDecodeV1)
	if !ok {
		t.Fatal("missing PD registration")
	}
	if !strings.Contains(entry.ReferenceOnlyNote, "does not certify production") {
		t.Fatalf("missing reference-only note: %#v", entry)
	}
	if reg.SupportsEngine(plans.PlanPrefillDecodeV1, "vllm-native-pd/v1") {
		t.Fatal("must not claim unsupported production engine")
	}
}
