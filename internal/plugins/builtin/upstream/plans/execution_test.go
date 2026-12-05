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
	if _, err := plans.ValidatePickExecution(plugin.PickResult{
		PlanType: "unknown/v1",
	}, "", registry, granted, candidate); err == nil {
		t.Fatal("unregistered plan type must be rejected")
	}
}
