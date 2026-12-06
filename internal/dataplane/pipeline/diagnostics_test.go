package pipeline_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestExplainSkipsSideEffectsAndNeverSelectsLeaseStages(t *testing.T) {
	t.Parallel()
	admit := &fakeRequestAdmittor{result: plugin.AdmitResult{
		Lease: &plugin.Lease{ID: "should-not-issue", Scope: plugin.LeaseScopeRequest},
	}}
	runner := pipeline.New()
	runner.RequestAdmittors = map[string]plugin.RequestAdmittor{"admit": admit}
	runner.L1Selectors = map[string]plugin.L1Selector{
		"select": fakeL1Selector{candidate: "pool-a"},
	}
	plan := decisionPlan()
	result, err := runner.Explain(context.Background(), pipeline.DecisionRequest{
		Plan: plan, Entry: plan.EntryMatches[0], Route: plan.AuthorizedRoutes[0],
		Meta: meta.RequestMeta{OperationID: "openai.chat", RouteKey: "model-a"},
		Mode: plugin.CallModeExplain,
	})
	if err != nil {
		t.Fatal(err)
	}
	if admit.calls != 0 || admit.releases != 0 {
		t.Fatalf("explain must not call request admit: calls=%d releases=%d", admit.calls, admit.releases)
	}
	if result.Selected["poolId"] != "pool-a" {
		t.Fatalf("selected = %#v", result.Selected)
	}
	if len(result.SideEffects) != 0 {
		t.Fatalf("sideEffects = %#v", result.SideEffects)
	}
	foundUnsupported := false
	for _, event := range result.Trace {
		if event.Stage == plugin.StageRequestAdmit && event.Status == "unsupported" {
			foundUnsupported = true
		}
	}
	if !foundUnsupported {
		t.Fatalf("expected unsupported RequestAdmit mark: %#v", result.Trace)
	}
	raw, err := pipeline.MarshalTrace(result)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["redacted"] != true {
		t.Fatalf("trace must declare redacted=true: %#v", decoded)
	}
}

func TestDecideShadowSkipsLeaseAcquisition(t *testing.T) {
	t.Parallel()
	admit := &fakeRequestAdmittor{result: plugin.AdmitResult{
		Lease: &plugin.Lease{ID: "lease", Scope: plugin.LeaseScopeRequest},
	}}
	runner := pipeline.New()
	runner.RequestAdmittors = map[string]plugin.RequestAdmittor{"admit": admit}
	runner.L1Selectors = map[string]plugin.L1Selector{
		"select": fakeL1Selector{candidate: "pool-a"},
	}
	plan := decisionPlan()
	decision, err := runner.Decide(context.Background(), pipeline.DecisionRequest{
		Plan: plan, Entry: plan.EntryMatches[0], Route: plan.AuthorizedRoutes[0],
		Meta: meta.RequestMeta{OperationID: "openai.chat", RouteKey: "model-a"},
		Mode: plugin.CallModeShadow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if admit.calls != 0 {
		t.Fatalf("shadow must skip request admit, calls=%d", admit.calls)
	}
	if decision.Pool.ID != "pool-a" {
		t.Fatalf("pool = %q", decision.Pool.ID)
	}
	if err := decision.Finish(context.Background(), plugin.FinishReasonCompleted); err != nil {
		t.Fatal(err)
	}
}
