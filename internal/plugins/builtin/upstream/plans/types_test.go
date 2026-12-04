package plans_test

import (
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestValidatePrefillDecodePoolScope(t *testing.T) {
	t.Parallel()

	plan := plans.PrefillDecodeV1{
		SchemaVersion: plans.PlanPrefillDecodeV1,
		PoolID:        "pool-a",
		Prefill:       plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "ep-p", Generation: "g1"},
		Decode:        plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "ep-d", Generation: "g2"},
		Handoff:       plans.HandoffSpec{EngineProtocol: plans.EngineMockPDV1},
	}
	granted := plans.GrantedPool{
		PoolID: "pool-a",
		Endpoints: map[string]string{
			"ep-p": "g1",
			"ep-d": "g2",
		},
	}
	if err := plans.ValidatePrefillDecodeV1(plan, granted); err != nil {
		t.Fatal(err)
	}

	crossPool := granted
	crossPool.PoolID = "pool-b"
	if err := plans.ValidatePrefillDecodeV1(plan, crossPool); err == nil {
		t.Fatal("expected pool mismatch")
	}

	stale := granted
	stale.Endpoints["ep-d"] = "other"
	if err := plans.ValidatePrefillDecodeV1(plan, stale); err == nil {
		t.Fatal("expected generation mismatch")
	}
}

func TestAggregateStepEvidenceNeverNotSentAfterPartialSend(t *testing.T) {
	t.Parallel()

	got := plans.AggregateStepEvidence([]plans.StepEvidence{
		{Role: plans.RolePrefill, Evidence: plugin.SendEvidence{State: plugin.SendStateSent, AllStepsNotSent: false}},
		{Role: plans.RoleDecode, Evidence: plugin.SendEvidence{State: plugin.SendStateNotSent, AllStepsNotSent: true}},
	})
	if got.State == plugin.SendStateNotSent || got.AllStepsNotSent {
		t.Fatalf("partial send must not report not_sent: %+v", got)
	}
	if got.State != plugin.SendStateSent {
		t.Fatalf("state = %q, want sent", got.State)
	}
}

func TestAggregateUsageDoesNotSumRoles(t *testing.T) {
	t.Parallel()

	one := int64(1)
	two := int64(2)
	perRole := map[string]meta.Usage{
		plans.RolePrefill: {Availability: meta.UsageReported, InputTokens: &one},
		plans.RoleDecode:  {Availability: meta.UsageReported, OutputTokens: &two},
	}
	got := plans.AggregateUsage(nil, perRole)
	if got.Availability != meta.UsageMissing {
		t.Fatalf("availability = %q, want missing", got.Availability)
	}
	if got.InputTokens != nil || got.OutputTokens != nil || got.TotalTokens != nil {
		t.Fatalf("must not invent summed tokens: %+v", got)
	}

	auth := &meta.Usage{Availability: meta.UsageReported, TotalTokens: &two}
	got = plans.AggregateUsage(auth, perRole)
	if got.TotalTokens == nil || *got.TotalTokens != 2 {
		t.Fatalf("authoritative aggregate lost: %+v", got)
	}
}

func TestRegistryRejectsUnregistered(t *testing.T) {
	t.Parallel()

	reg := plans.NewRegistry()
	if err := reg.Require(plans.PlanPrefillDecodeV1); err == nil {
		t.Fatal("expected unregistered rejection")
	}
	if err := reg.Register(plans.Registration{
		PlanType:         plans.PlanPrefillDecodeV1,
		ExecutorKey:      "pdexec@builtin",
		SupportedEngines: []string{plans.EngineMockPDV1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Require(plans.PlanPrefillDecodeV1); err != nil {
		t.Fatal(err)
	}
	if err := reg.RequireEngine(plans.PlanPrefillDecodeV1, "vllm-pd/v9"); err == nil {
		t.Fatal("expected unsupported engine rejection")
	}
}
