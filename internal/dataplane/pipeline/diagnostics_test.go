package pipeline_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/sessionsticky"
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

func namespacedDecisionPlan() planv1.Plan {
	endpoint := func(id, generation string) []planv1.StaticEndpoint {
		return []planv1.StaticEndpoint{{
			ID: id, Generation: generation, Address: "https://upstream.example.test", Selectable: true,
		}}
	}
	return planv1.Plan{
		EntryMatches: []planv1.EntryMatch{
			{EntryID: "chat", Namespace: "default", MatchMode: "by_model"},
			{EntryID: "chat", Namespace: "team-a", MatchMode: "by_model"},
		},
		AuthorizedRoutes: []planv1.AuthorizedRoute{
			{
				Namespace: "default", EntryID: "chat", RouteKey: "model-a", OperationID: "openai.chat",
				PoolTargets: []planv1.PoolTarget{{PoolID: "pool-a", Weight: 1}},
			},
			{
				Namespace: "team-a", EntryID: "chat", RouteKey: "model-a", OperationID: "openai.chat",
				PoolTargets: []planv1.PoolTarget{{Namespace: "team-a", PoolID: "pool-b", Weight: 1}},
			},
		},
		Pools: []planv1.BackendPool{
			{ID: "pool-a", Namespace: "default", Kind: "self_hosted", StaticEndpoints: endpoint("endpoint-a", "gen-a")},
			{ID: "pool-b", Namespace: "team-a", Kind: "self_hosted", StaticEndpoints: endpoint("endpoint-b", "gen-b")},
		},
		Stages: []planv1.Stage{
			{
				MountID: "select-default", Namespace: "default", Scope: "route/chat/model-a",
				Category: "l1", Stage: plugin.StageSelect,
			},
			{
				MountID: "select-team", Namespace: "team-a", Scope: "team-a/route/chat/model-a",
				Category: "l1", Stage: plugin.StageSelect,
			},
		},
	}
}

// TestExplainIsolatesNamespaces uses identical entry, route, pool and stage
// names in two namespaces; each explain must stay inside the asked namespace.
func TestExplainIsolatesNamespaces(t *testing.T) {
	t.Parallel()
	runner := pipeline.New()
	runner.L1Selectors = map[string]plugin.L1Selector{
		"select-default": fakeL1Selector{candidate: "pool-a"},
		"select-team":    fakeL1Selector{candidate: "pool-b"},
	}
	plan := namespacedDecisionPlan()

	for _, tc := range []struct {
		namespace  string
		wantPool   string
		wantSelect string
		wantEP     string
	}{
		{namespace: "default", wantPool: "pool-a", wantSelect: "select-default", wantEP: "endpoint-a"},
		{namespace: "team-a", wantPool: "pool-b", wantSelect: "select-team", wantEP: "endpoint-b"},
	} {
		t.Run(tc.namespace, func(t *testing.T) {
			var entry planv1.EntryMatch
			var route planv1.AuthorizedRoute
			for _, e := range plan.EntryMatches {
				if e.Namespace == tc.namespace {
					entry = e
				}
			}
			for _, r := range plan.AuthorizedRoutes {
				if r.Namespace == tc.namespace {
					route = r
				}
			}
			result, err := runner.Explain(context.Background(), pipeline.DecisionRequest{
				Plan: plan, Entry: entry, Route: route,
				Meta: meta.RequestMeta{OperationID: "openai.chat", RouteKey: "model-a"},
				Mode: plugin.CallModeExplain,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Selected["poolId"] != tc.wantPool || result.Selected["endpointId"] != tc.wantEP {
				t.Fatalf("selected = %#v, want pool %s / endpoint %s", result.Selected, tc.wantPool, tc.wantEP)
			}
			found := false
			for _, event := range result.Trace {
				if event.Stage == plugin.StageSelect && event.MountID == tc.wantSelect {
					found = true
				}
				if event.Stage == plugin.StageSelect && event.MountID != tc.wantSelect {
					t.Fatalf("namespace %s evaluated stage from %q: %#v", tc.namespace, event.MountID, result.Trace)
				}
			}
			if !found {
				t.Fatalf("namespace %s did not evaluate its select stage: %#v", tc.namespace, result.Trace)
			}
		})
	}
}

func scoreDecisionPlan(optional bool) planv1.Plan {
	return planv1.Plan{
		EntryMatches: []planv1.EntryMatch{{EntryID: "chat", MatchMode: "by_model"}},
		AuthorizedRoutes: []planv1.AuthorizedRoute{{
			EntryID: "chat", RouteKey: "model-a", OperationID: "openai.chat",
			PoolTargets: []planv1.PoolTarget{{PoolID: "pool-a", Weight: 1}},
		}},
		Pools: []planv1.BackendPool{{
			ID: "pool-a", Kind: "self_hosted",
			StaticEndpoints: []planv1.StaticEndpoint{
				{ID: "ep-a", Generation: "gen-a", Address: "https://upstream.example.test", Selectable: true},
				{ID: "ep-b", Generation: "gen-b", Address: "https://upstream.example.test", Selectable: true},
			},
		}},
		Stages: []planv1.Stage{
			{MountID: "select", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageSelect},
			{
				MountID: "score", Scope: "pool/pool-a", Category: "l2", Stage: plugin.StageScore,
				Optional: optional,
			},
		},
	}
}

func scoreRunner() *pipeline.Runner {
	runner := pipeline.New()
	runner.L1Selectors = map[string]plugin.L1Selector{
		"select": fakeL1Selector{candidate: "pool-a"},
	}
	runner.L2Scorers = map[string]plugin.L2Scorer{
		"score": fakeL2Scorer{}, // empty scores
	}
	return runner
}

// TestExplainAndLiveAgreeOnEmptyScores proves both paths share the rule that
// a required score stage with no scores fails closed while an optional one
// is skipped.
func TestExplainAndLiveAgreeOnEmptyScores(t *testing.T) {
	t.Parallel()
	for _, optional := range []bool{false, true} {
		t.Run(map[bool]string{false: "required", true: "optional"}[optional], func(t *testing.T) {
			runner := scoreRunner()
			plan := scoreDecisionPlan(optional)
			req := pipeline.DecisionRequest{
				Plan: plan, Entry: plan.EntryMatches[0], Route: plan.AuthorizedRoutes[0],
				Meta: meta.RequestMeta{OperationID: "openai.chat", RouteKey: "model-a"},
				Mode: plugin.CallModeExplain,
			}

			liveReq := req
			liveReq.Mode = plugin.CallModeLive
			decision, liveErr := runner.Decide(context.Background(), liveReq)
			if liveErr != nil {
				_ = decision.Finish(context.Background(), plugin.FinishReasonFailed)
			}

			result, err := runner.Explain(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			explainFailed := false
			for _, event := range result.Trace {
				if event.Stage == "l2" && event.Status == "error" {
					explainFailed = true
				}
			}

			if optional {
				if liveErr != nil {
					t.Fatalf("optional score must skip in live path: %v", liveErr)
				}
				_ = decision.Finish(context.Background(), plugin.FinishReasonCompleted)
				if explainFailed {
					t.Fatalf("optional score must skip in explain path: %#v", result.Trace)
				}
				if result.Selected["endpointId"] != "ep-a" {
					t.Fatalf("optional score selected = %#v", result.Selected)
				}
				return
			}

			var fault *pipeline.Fault
			if !errors.As(liveErr, &fault) || fault.Class != "l2_score_missing" {
				t.Fatalf("required empty score live error = %#v", liveErr)
			}
			if !explainFailed {
				t.Fatalf("required empty score must fail in explain too: %#v", result.Trace)
			}
			if len(result.Selected) != 0 {
				t.Fatalf("failed explain must not report a selection: %#v", result.Selected)
			}
		})
	}
}

type countingSelector struct{ calls int }

func (*countingSelector) Close(context.Context) error { return nil }
func (c *countingSelector) Select(context.Context, plugin.L1DecisionInput) (plugin.SelectResult, error) {
	c.calls++
	return plugin.SelectResult{CandidateID: "pool-a"}, nil
}

// TestExplainNeverDialsExternalStages asserts external carriers are marked
// unsupported, produce no plugin calls, and cannot yield a partial selection.
func TestExplainNeverDialsExternalStages(t *testing.T) {
	t.Parallel()
	plan := decisionPlan()
	plan.Stages = append(plan.Stages, planv1.Stage{
		MountID: "remote-select", Scope: "route/chat/model-a", Category: "l1",
		Stage: plugin.StageSelect, Carrier: "grpc",
	})
	remote := &countingSelector{}
	runner := pipeline.New()
	runner.L1Selectors = map[string]plugin.L1Selector{
		"select":        fakeL1Selector{candidate: "pool-a"},
		"remote-select": remote,
	}
	result, err := runner.Explain(context.Background(), pipeline.DecisionRequest{
		Plan: plan, Entry: plan.EntryMatches[0], Route: plan.AuthorizedRoutes[0],
		Meta: meta.RequestMeta{OperationID: "openai.chat", RouteKey: "model-a"},
		Mode: plugin.CallModeExplain,
	})
	if err != nil {
		t.Fatal(err)
	}
	if remote.calls != 0 {
		t.Fatalf("external stage was invoked during explain: calls=%d", remote.calls)
	}
	unsupported, partial := false, false
	for _, event := range result.Trace {
		if event.Stage == plugin.StageSelect && event.Status == "unsupported" {
			unsupported = true
		}
		if event.Stage == "explain" && event.Status == "partial" {
			partial = true
		}
	}
	if !unsupported || !partial {
		t.Fatalf("expected unsupported + partial trace: %#v", result.Trace)
	}
	if len(result.Selected) != 0 {
		t.Fatalf("partial explain must not report a selection: %#v", result.Selected)
	}
}

func TestAffinityProjectionInExplain(t *testing.T) {
	plan := scoreDecisionPlan(true)
	plan.Stages[1].PluginName = "session-sticky"
	runner := scoreRunner()
	inst, err := sessionsticky.Factory{}.Create(t.Context(), []byte(`{"sessionHeader":"X-InferBraid-Session"}`))
	if err != nil {
		t.Fatal(err)
	}
	runner.L2Scorers["score"] = inst.(plugin.L2Scorer)
	for _, digest := range []string{"", "scoped-digest-a", "scoped-digest-b"} {
		req := pipeline.DecisionRequest{Plan: plan, Entry: plan.EntryMatches[0], Route: plan.AuthorizedRoutes[0], Affinity: digest, Mode: plugin.CallModeLive, Meta: meta.RequestMeta{OperationID: "openai.chat", RouteKey: "model-a", Extensions: map[string]any{"headers": map[string]string{"X-InferBraid-Session": "raw-session"}}}}
		live, err := runner.Decide(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		_ = live.Finish(t.Context(), plugin.FinishReasonCompleted)
		req.Mode = plugin.CallModeExplain
		result, err := runner.Explain(t.Context(), req)
		if err != nil || result.Selected["endpointId"] != live.Endpoint.ID {
			t.Fatalf("explain %+v live %s err %v", result, live.Endpoint.ID, err)
		}
		raw, err := json.Marshal(result.Trace)
		if err != nil {
			t.Fatal(err)
		}
		trace := string(raw)
		if strings.Contains(trace, "raw-session") || strings.Contains(trace, "scoped-digest") || strings.Contains(trace, "affinity_hint_absent") != (digest == "") || strings.Contains(trace, `"scores":[]`) != (digest == "") {
			t.Fatal(trace)
		}
	}
}

func TestExplainAndLiveRejectNaNBeforeSelection(t *testing.T) {
	runner := scoreRunner()
	runner.L2Scorers["score"] = fakeL2Scorer{scores: []plugin.CandidateScore{{CandidateID: "ep-a", Score: math.NaN()}}}
	plan := scoreDecisionPlan(false)
	req := pipeline.DecisionRequest{
		Plan: plan, Entry: plan.EntryMatches[0], Route: plan.AuthorizedRoutes[0],
		Meta: meta.RequestMeta{OperationID: "openai.chat", RouteKey: "model-a"}, Mode: plugin.CallModeLive,
	}
	_, err := runner.Decide(t.Context(), req)
	if fault, ok := errors.AsType[*pipeline.Fault](err); !ok || fault.Class != "l2_score_invalid" {
		t.Fatalf("live fault = %v", err)
	}
	req.Mode = plugin.CallModeExplain
	result, err := runner.Explain(t.Context(), req)
	if err != nil || len(result.Selected) != 0 {
		t.Fatalf("explain=%+v err=%v", result, err)
	}
	for _, event := range result.Trace {
		if event.Stage == "l2" && event.Status == "error" {
			return
		}
	}
	t.Fatalf("missing L2 error: %+v", result.Trace)
}
