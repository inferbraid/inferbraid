package plans_test

import (
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestValidatePickExecutionRejectsIllegalPlanPayloads(t *testing.T) {
	t.Parallel()
	registry := plans.DefaultRegistry()
	granted := plans.GrantedPool{
		PoolID: "pool-1",
		Endpoints: map[string]string{
			"ep-1": "g1", "prefill": "g2", "decode": "g3",
		},
	}
	candidate := plugin.Candidate{ID: "ep-1", Generation: "g1"}
	if _, err := plans.ValidatePickExecution(plugin.PickResult{
		PlanType:      plans.PlanHTTPSingleEndpointV1,
		ExecutionPlan: []byte(`{"targetId":"ep-2","generation":"g1"}`),
	}, plans.PlanHTTPSingleEndpointV1, registry, granted, candidate); err == nil {
		t.Fatal("foreign endpoint target must be rejected")
	}
	valid, err := plans.ValidatePickExecution(plugin.PickResult{
		PlanType:      plans.PlanHTTPSingleEndpointV1,
		ExecutionPlan: []byte(`{"schemaVersion":"http-single-endpoint/v1","targetId":"ep-1","generation":"g1"}`),
	}, plans.PlanHTTPSingleEndpointV1, registry, granted, candidate)
	if err != nil || valid.TargetID != "ep-1" || valid.TargetGeneration != "g1" {
		t.Fatalf("valid single-endpoint plan = %#v, %v", valid, err)
	}

	pdPlan, err := plans.MarshalPrefillDecodeV1(plans.PrefillDecodeV1{
		SchemaVersion: plans.PlanPrefillDecodeV1, PoolID: "pool-1",
		Prefill: plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "prefill", Generation: "g2"},
		Decode:  plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "decode", Generation: "g3"},
		Handoff: plans.HandoffSpec{EngineProtocol: plans.EngineMockPDV1},
	})
	if err != nil {
		t.Fatal(err)
	}
	pd, err := plans.ValidatePickExecution(plugin.PickResult{
		PlanType: plans.PlanPrefillDecodeV1, ExecutionPlan: pdPlan,
	}, "", registry, granted, plugin.Candidate{ID: "prefill", Generation: "g2"})
	if err != nil {
		t.Fatal(err)
	}
	if pd.PrefillDecode == nil || pd.PrefillDecode.Decode.EndpointID != "decode" {
		t.Fatalf("validated PD plan = %#v", pd)
	}
	if len(pd.Targets) != 2 || pd.Targets[0].EndpointID != "prefill" || pd.Targets[1].EndpointID != "decode" {
		t.Fatalf("validated PD targets = %#v", pd.Targets)
	}
	if _, err := plans.ValidatePickExecution(plugin.PickResult{
		PlanType: "unknown/v1",
	}, "", registry, granted, candidate); err == nil {
		t.Fatal("unregistered plan type must be rejected")
	}
}

func TestRegistryRegisterEngineAndCustomPlanValidator(t *testing.T) {
	t.Parallel()
	reg := plans.DefaultRegistry()
	if err := reg.RegisterEngine(plans.PlanPrefillDecodeV1, "custom-pd/v1"); err != nil {
		t.Fatalf("RegisterEngine failed: %v", err)
	}
	if !reg.SupportsEngine(plans.PlanPrefillDecodeV1, "custom-pd/v1") {
		t.Fatal("expected registered engine to be supported")
	}
	if err := reg.RegisterEngine("missing/v1", "custom-pd/v1"); err == nil {
		t.Fatal("expected unregistered plan type to reject RegisterEngine")
	}

	granted := plans.GrantedPool{
		PoolID:    "pool-1",
		Endpoints: map[string]string{"ep-a": "g1", "ep-b": "g2"},
	}
	if err := reg.Register(plans.Registration{
		PlanType:    "custom-multi/v1",
		ExecutorKey: "custom@v1",
		Validate: func(_ []byte, _ string, _ plans.GrantedPool, _ plugin.Candidate) (plans.ValidatedExecution, error) {
			return plans.ValidatedExecution{
				Targets: []plans.RoleBinding{
					{Role: "stage1", EndpointID: "ep-a", Generation: "g1"},
					{Role: "stage2", EndpointID: "ep-b", Generation: "g2"},
				},
			}, nil
		},
	}); err != nil {
		t.Fatalf("Register custom plan failed: %v", err)
	}
	validated, err := plans.ValidatePickExecution(plugin.PickResult{
		CandidateID: "ep-a",
		PlanType:    "custom-multi/v1",
		PlanVersion: "custom-multi/v1",
	}, "", reg, granted, plugin.Candidate{ID: "ep-a", Generation: "g1"})
	if err != nil {
		t.Fatalf("ValidatePickExecution custom plan failed: %v", err)
	}
	if len(validated.Targets) != 2 || validated.Targets[1].EndpointID != "ep-b" {
		t.Fatalf("validated targets = %#v", validated.Targets)
	}

	// Host must still reject unauthorized targets returned by a custom validator.
	if err := reg.Register(plans.Registration{
		PlanType:    "leaky-custom/v1",
		ExecutorKey: "leaky@v1",
		Validate: func(_ []byte, _ string, _ plans.GrantedPool, _ plugin.Candidate) (plans.ValidatedExecution, error) {
			return plans.ValidatedExecution{
				Targets: []plans.RoleBinding{
					{Role: "stage1", EndpointID: "ep-outside", Generation: "g9"},
				},
			}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := plans.ValidatePickExecution(plugin.PickResult{
		CandidateID: "ep-a",
		PlanType:    "leaky-custom/v1",
	}, "", reg, granted, plugin.Candidate{ID: "ep-a", Generation: "g1"}); err == nil {
		t.Fatal("host must reject unauthorized targets returned by custom validator")
	}
}
