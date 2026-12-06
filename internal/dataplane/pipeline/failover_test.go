package pipeline_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l1/failover"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestPoolHealthAvoidsCooldownAndHalfOpens(t *testing.T) {
	t.Parallel()
	health := pipeline.NewPoolHealth(pipeline.PoolHealthOptions{
		FailureThreshold: 1, Cooldown: 20 * time.Millisecond,
		HalfOpenProbes: 1, SuccessesToRecover: 2,
	})
	health.RecordFailure("pool-a")
	if health.Available("pool-a") {
		t.Fatal("failed pool must be avoided during cooldown")
	}
	time.Sleep(30 * time.Millisecond)
	if !health.Available("pool-a") {
		t.Fatal("one half-open probe must be allowed after cooldown")
	}
	if health.Available("pool-a") {
		t.Fatal("half-open probes must be bounded")
	}
	health.RecordSuccess("pool-a")
	if health.Available("pool-a") {
		t.Fatal("second half-open probe should still be blocked")
	}
	health.RecordSuccess("pool-a")
	if !health.Available("pool-a") {
		t.Fatal("pool must return to service after bounded successes")
	}
}

func TestFailoverReusesRequestAdmissionAndReleasesOldPoolLease(t *testing.T) {
	t.Parallel()
	requestAdmit := &fakeRequestAdmittor{result: plugin.AdmitResult{
		Lease: &plugin.Lease{ID: "request-lease", Scope: plugin.LeaseScopeRequest},
	}}
	poolAdmit := &countingPoolAdmittor{}
	runner := pipeline.New()
	runner.RequestAdmittors = map[string]plugin.RequestAdmittor{"request-admit": requestAdmit}
	runner.L1Admittors = map[string]plugin.L1Admittor{"pool-admit": poolAdmit}

	config, err := json.Marshal(map[string]any{
		"order": []string{"pool-a", "pool-c", "pool-b"}, "retryOn": []string{"upstream_not_sent"}, "maxAttempts": 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	instance, err := (failover.Factory{}).Create(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	runner.L1Failovers = map[string]plugin.L1FailOverer{"failover": instance.(plugin.L1FailOverer)}
	applied := failoverPlan(config)
	applied.Pools = append(applied.Pools, planv1.BackendPool{
		ID: "pool-c", Kind: "self_hosted", StaticEndpoints: []planv1.StaticEndpoint{
			{ID: "c-1", Generation: "g1", Address: "https://preferred-backup.example.test", Selectable: true},
		},
	})
	// Declaration order lists pool-b first, but the plugin selects pool-c.
	applied.AuthorizedRoutes[0].PoolTargets = append(applied.AuthorizedRoutes[0].PoolTargets,
		planv1.PoolTarget{PoolID: "pool-c", Weight: 0})
	decision, err := runner.Decide(context.Background(), pipeline.DecisionRequest{
		Plan: applied, Entry: applied.EntryMatches[0], Route: applied.AuthorizedRoutes[0],
		Meta: meta.RequestMeta{OperationID: "openai.chat", RouteKey: "model-a"}, RequestID: "request-1",
	})
	if err != nil || decision.Pool.ID != "pool-a" {
		t.Fatalf("first decision = %s, err = %v", decision.Pool.ID, err)
	}
	next, err := runner.Failover(context.Background(), decision, "upstream_not_sent")
	if err != nil || next.Pool.ID != "pool-c" {
		t.Fatalf("failover decision = %s, err = %v", next.Pool.ID, err)
	}
	if requestAdmit.calls != 1 || requestAdmit.releases != 0 {
		t.Fatalf("request admit calls=%d releases=%d", requestAdmit.calls, requestAdmit.releases)
	}
	if poolAdmit.created != 2 || poolAdmit.released["pool-a"] != 1 {
		t.Fatalf("pool leases created=%d old releases=%d", poolAdmit.created, poolAdmit.released["pool-a"])
	}
	if next.Attempt != 1 || next.AttemptBudget != 2 {
		t.Fatalf("attempt=%d budget=%d", next.Attempt, next.AttemptBudget)
	}
	if err := next.Finish(context.Background(), plugin.FinishReasonCompleted); err != nil {
		t.Fatal(err)
	}
	if poolAdmit.released["pool-c"] != 1 || requestAdmit.releases != 1 {
		t.Fatalf("final cleanup pool-c=%d request=%d", poolAdmit.released["pool-c"], requestAdmit.releases)
	}
}

func TestFailoverDoesNotUseZeroWeightPoolForNormalTraffic(t *testing.T) {
	t.Parallel()
	runner := pipeline.New()
	runner.RequestAdmittors = map[string]plugin.RequestAdmittor{
		"request-admit": &fakeRequestAdmittor{},
	}
	runner.L1Admittors = map[string]plugin.L1Admittor{"pool-admit": &countingPoolAdmittor{}}
	config, _ := json.Marshal(map[string]any{"order": []string{"pool-a", "pool-b"}})
	applied := failoverPlan(config)
	decision, err := runner.Decide(context.Background(), pipeline.DecisionRequest{
		Plan: applied, Entry: applied.EntryMatches[0], Route: applied.AuthorizedRoutes[0],
	})
	if err != nil || decision.Pool.ID != "pool-a" {
		t.Fatalf("pool = %s, err = %v", decision.Pool.ID, err)
	}
}

func failoverPlan(config json.RawMessage) planv1.Plan {
	return planv1.Plan{
		EntryMatches: []planv1.EntryMatch{{EntryID: "chat", MatchMode: "by_model"}},
		AuthorizedRoutes: []planv1.AuthorizedRoute{{
			EntryID: "chat", RouteKey: "model-a", OperationID: "openai.chat",
			PoolTargets: []planv1.PoolTarget{{PoolID: "pool-a", Weight: 1}, {PoolID: "pool-b", Weight: 0}},
		}},
		Pools: []planv1.BackendPool{
			{ID: "pool-a", Kind: "self_hosted", StaticEndpoints: []planv1.StaticEndpoint{{
				ID: "a-1", Generation: "g1", Address: "https://primary.example.test", Selectable: true,
			}}},
			{ID: "pool-b", Kind: "self_hosted", StaticEndpoints: []planv1.StaticEndpoint{{
				ID: "b-1", Generation: "g1", Address: "https://backup.example.test", Selectable: true,
			}}},
		},
		Stages: []planv1.Stage{
			{MountID: "request-admit", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageRequestAdmit},
			{MountID: "pool-admit", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageAdmit},
			{MountID: "failover", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageFailover, Config: config},
		},
	}
}

type countingPoolAdmittor struct {
	created  int
	released map[string]int
}

func (a *countingPoolAdmittor) Close(context.Context) error { return nil }
func (a *countingPoolAdmittor) Admit(_ context.Context, in plugin.PoolAdmitInput) (plugin.AdmitResult, error) {
	if a.released == nil {
		a.released = make(map[string]int)
	}
	a.created++
	return plugin.AdmitResult{Lease: &plugin.Lease{
		ID: in.PoolID + "-lease", Scope: plugin.LeaseScopePool, ResourceID: in.PoolID,
	}}, nil
}
func (a *countingPoolAdmittor) RenewLease(context.Context, plugin.Lease, string) (plugin.Lease, error) {
	return plugin.Lease{}, errors.New("not expected")
}
func (a *countingPoolAdmittor) ReleaseLease(_ context.Context, lease plugin.Lease, _ string) error {
	a.released[lease.ResourceID]++
	return nil
}
func (a *countingPoolAdmittor) OnFinish(context.Context, plugin.Lease, plugin.FinishReason) error {
	return nil
}

func TestAuthorizeRouteInNamespaceSeparatesSameNamedResources(t *testing.T) {
	t.Parallel()
	routes := []planv1.AuthorizedRoute{{
		Namespace: "team-a", EntryID: "chat", RouteKey: "model-a", OperationID: "openai.chat",
	}}
	if _, err := pipeline.AuthorizeRouteInNamespace(routes, "team-a", "chat", "model-a", "openai.chat", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pipeline.AuthorizeRouteInNamespace(routes, "team-b", "chat", "model-a", "openai.chat", nil); !errors.Is(err, pipeline.ErrRouteNotFound) {
		t.Fatalf("cross-namespace route err = %v", err)
	}
}

func TestL1SelectAllowedPoolsCannotWidenAuthorization(t *testing.T) {
	t.Parallel()
	runner := pipeline.New()
	runner.L1Selectors = map[string]plugin.L1Selector{
		"select": fakeL1Selector{candidate: "pool-b"},
	}
	stage := planv1.Stage{
		MountID: "select", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageSelect,
		AllowedPools: []string{"default/pool-a"},
	}
	applied := decisionPlan()
	applied.AuthorizedRoutes[0].PoolTargets = append(applied.AuthorizedRoutes[0].PoolTargets,
		planv1.PoolTarget{PoolID: "pool-b", Weight: 1})
	applied.Pools = append(applied.Pools, planv1.BackendPool{
		ID: "pool-b", Kind: "self_hosted", StaticEndpoints: []planv1.StaticEndpoint{{
			ID: "b-1", Generation: "g1", Address: "https://backup.example.test", Selectable: true,
		}},
	})
	applied.Stages = []planv1.Stage{stage}
	_, err := runner.Decide(context.Background(), pipeline.DecisionRequest{
		Plan: applied, Entry: applied.EntryMatches[0], Route: applied.AuthorizedRoutes[0],
	})
	if !errors.Is(err, pipeline.ErrIllegalCandidate) {
		t.Fatalf("err = %v", err)
	}
}

func TestL2ScoresAreAggregatedAndPassedToPick(t *testing.T) {
	t.Parallel()
	var picked []plugin.CandidateScore
	runner := pipeline.New()
	runner.L2Scorers = map[string]plugin.L2Scorer{
		"score-weight": fakeL2Scorer{scores: []plugin.CandidateScore{{CandidateID: "endpoint-a", Score: 1}}},
		"score-zero":   fakeL2Scorer{scores: []plugin.CandidateScore{{CandidateID: "endpoint-a", Score: 0}}},
	}
	runner.L2Pickers = map[string]plugin.L2Picker{
		"pick": capturePicker{scores: &picked},
	}
	applied := decisionPlan()
	applied.Stages = []planv1.Stage{
		{MountID: "score-weight", Scope: "pool/pool-a", Category: "l2", Stage: plugin.StageScore, ScoreWeight: 3},
		{MountID: "score-zero", Scope: "pool/pool-a", Category: "l2", Stage: plugin.StageScore, ScoreWeight: 1},
		{MountID: "pick", Scope: "pool/pool-a", Category: "l2", Stage: plugin.StagePick},
	}
	decision, err := runner.Decide(context.Background(), pipeline.DecisionRequest{
		Plan: applied, Entry: applied.EntryMatches[0], Route: applied.AuthorizedRoutes[0],
	})
	if err != nil || decision.Endpoint.ID != "endpoint-a" {
		t.Fatalf("decision = %#v, err = %v", decision.Endpoint, err)
	}
	if len(picked) != 1 || picked[0].Score < 0.74 || picked[0].Score > 0.76 {
		t.Fatalf("aggregated scores = %#v, want ~0.75", picked)
	}
}

func TestPickInflightReleasedOnRequestFinish(t *testing.T) {
	t.Parallel()
	for _, reason := range []plugin.FinishReason{
		plugin.FinishReasonCompleted,
		plugin.FinishReasonFailed,
		plugin.FinishReasonCanceled,
	} {
		t.Run(string(reason), func(t *testing.T) {
			picker := &cleanupPicker{candidateID: "endpoint-a"}
			runner := pipeline.New()
			runner.L2Pickers = map[string]plugin.L2Picker{"pick": picker}
			applied := decisionPlan()
			applied.Stages = []planv1.Stage{{
				MountID: "pick", Scope: "pool/pool-a", Category: "l2", Stage: plugin.StagePick,
			}}

			decision, err := runner.Decide(t.Context(), pipeline.DecisionRequest{
				Plan: applied, Entry: applied.EntryMatches[0], Route: applied.AuthorizedRoutes[0],
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := decision.Finish(t.Context(), reason); err != nil {
				t.Fatal(err)
			}
			if err := decision.Finish(t.Context(), reason); err != nil {
				t.Fatal(err)
			}
			if got := picker.released.Load(); got != 1 {
				t.Fatalf("release count = %d, want 1", got)
			}
		})
	}
}

func TestPickInflightReleasedWhenDecisionFailsValidation(t *testing.T) {
	t.Parallel()
	picker := &cleanupPicker{candidateID: "not-authorized"}
	runner := pipeline.New()
	runner.L2Pickers = map[string]plugin.L2Picker{"pick": picker}
	applied := decisionPlan()
	applied.Stages = []planv1.Stage{{
		MountID: "pick", Scope: "pool/pool-a", Category: "l2", Stage: plugin.StagePick,
	}}

	_, err := runner.Decide(t.Context(), pipeline.DecisionRequest{
		Plan: applied, Entry: applied.EntryMatches[0], Route: applied.AuthorizedRoutes[0],
	})
	if !errors.Is(err, pipeline.ErrIllegalCandidate) {
		t.Fatalf("err = %v, want illegal candidate", err)
	}
	if got := picker.released.Load(); got != 1 {
		t.Fatalf("release count = %d, want 1", got)
	}
}

type cleanupPicker struct {
	candidateID string
	released    atomic.Int32
}

func (*cleanupPicker) Close(context.Context) error { return nil }
func (p *cleanupPicker) Pick(context.Context, plugin.L2DecisionInput) (plugin.PickResult, error) {
	return plugin.PickResult{CandidateID: p.candidateID}, nil
}
func (p *cleanupPicker) ReleaseInflight(string) { p.released.Add(1) }

type fakeL2Scorer struct {
	scores []plugin.CandidateScore
}

func (fakeL2Scorer) Close(context.Context) error { return nil }
func (f fakeL2Scorer) Score(context.Context, plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	return plugin.ScoreResult{Scores: f.scores}, nil
}

type capturePicker struct {
	scores *[]plugin.CandidateScore
}

func (capturePicker) Close(context.Context) error { return nil }
func (p capturePicker) Pick(_ context.Context, in plugin.L2DecisionInput) (plugin.PickResult, error) {
	*p.scores = append([]plugin.CandidateScore(nil), in.AggregatedScores...)
	if len(in.Candidates) > 0 {
		return plugin.PickResult{CandidateID: in.Candidates[0].ID}, nil
	}
	return plugin.PickResult{}, nil
}

func TestOptionalScoreTimeoutSkipsButRequiredScoreFailsClosed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		optional bool
		policy   string
		wantErr  bool
	}{
		{name: "optional_skip", optional: true, policy: string(plugin.FailurePolicySkip)},
		{name: "required_fail_closed", optional: false, policy: "", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := pipeline.New()
			runner.L2Scorers = map[string]plugin.L2Scorer{"slow": &slowScorer{delay: 50 * time.Millisecond}}
			runner.L2Pickers = map[string]plugin.L2Picker{"pick": capturePicker{scores: &[]plugin.CandidateScore{}}}
			applied := decisionPlan()
			applied.Stages = []planv1.Stage{{
				MountID: "slow", Scope: "pool/pool-a", Category: "l2", Stage: plugin.StageScore,
				Optional: tc.optional, FailurePolicy: tc.policy, TimeoutMillis: 1,
			}, {
				MountID: "pick", Scope: "pool/pool-a", Category: "l2", Stage: plugin.StagePick,
			}}
			_, err := runner.Decide(context.Background(), pipeline.DecisionRequest{
				Plan: applied, Entry: applied.EntryMatches[0], Route: applied.AuthorizedRoutes[0],
			})
			if tc.wantErr && err == nil {
				t.Fatal("required score timeout must fail closed")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("optional score timeout should skip: %v", err)
			}
		})
	}
}

type slowScorer struct{ delay time.Duration }

func (*slowScorer) Close(context.Context) error { return nil }
func (s *slowScorer) Score(ctx context.Context, _ plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	select {
	case <-time.After(s.delay):
		return plugin.ScoreResult{Scores: []plugin.CandidateScore{{CandidateID: "endpoint-a", Score: 1}}}, nil
	case <-ctx.Done():
		return plugin.ScoreResult{}, ctx.Err()
	}
}
