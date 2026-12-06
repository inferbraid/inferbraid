package httpserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/internal/dataplane/httpserver"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/internal/dataplane/proxy"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type staticPicker struct {
	result plugin.PickResult
}

func (staticPicker) Close(context.Context) error { return nil }
func (p staticPicker) Pick(context.Context, plugin.L2DecisionInput) (plugin.PickResult, error) {
	return p.result, nil
}

func buildPDTestServer(
	t *testing.T,
	prefillURL, decodeURL, backupURL string,
	pickResult plugin.PickResult,
	planReg *plans.Registry,
	executors map[string]httpserver.PlanExecutor,
) *httpserver.Server {
	t.Helper()
	poolTargets := []planv1.PoolTarget{{PoolID: "pd-pool", Weight: 1}}
	pools := []planv1.BackendPool{{
		ID: "pd-pool", Kind: "self_hosted", UpstreamAuth: "none",
		Capabilities: map[string]string{"operation": "openai.chat"},
		StaticEndpoints: []planv1.StaticEndpoint{
			{ID: "prefill-1", Generation: "g-pre", Address: prefillURL, Selectable: true, Capabilities: map[string]string{"role": "prefill"}},
			{ID: "decode-1", Generation: "g-dec", Address: decodeURL, Selectable: true, Capabilities: map[string]string{"role": "decode"}},
		},
	}}
	stages := []planv1.Stage{
		{MountID: "auth", Category: "auth", Stage: plugin.StageAuthenticate, PluginName: "test-auth"},
		{MountID: "pd-pick", Scope: "pool/pd-pool", Category: "l2", Stage: plugin.StagePick, PluginName: "test-pick"},
	}
	if backupURL != "" {
		poolTargets = append(poolTargets, planv1.PoolTarget{PoolID: "backup-pool", Weight: 0})
		pools = append(pools, planv1.BackendPool{
			ID: "backup-pool", Kind: "self_hosted", UpstreamAuth: "none",
			Capabilities: map[string]string{"operation": "openai.chat"},
			StaticEndpoints: []planv1.StaticEndpoint{
				{ID: "backup-1", Generation: "g-bak", Address: backupURL, Selectable: true},
			},
		})
		stages = append(stages, planv1.Stage{
			MountID: "failover", Scope: "route/chat/model-a", Category: "l1", Stage: plugin.StageFailover,
			PluginName: "failover", Config: json.RawMessage(`{"maxAttempts":2}`),
		})
	}
	holder := &plan.Holder{}
	holder.Store(planv1.Plan{
		EntryMatches: []planv1.EntryMatch{{
			EntryID: "chat", Listener: "data", Host: "chat.example.test",
			PathPrefix: "", MatchMode: "by_model", AuthMode: "public", AuthMountID: "auth",
		}},
		AuthorizedRoutes: []planv1.AuthorizedRoute{{
			EntryID: "chat", RouteKey: "model-a", OperationID: "openai.chat",
			PoolTargets: poolTargets,
		}},
		Pools:  pools,
		Stages: stages,
	})
	runner := pipeline.New()
	runner.Authenticators = map[string]plugin.Authenticator{"auth": allowingAuth{}}
	runner.L2Pickers = map[string]plugin.L2Picker{"pd-pick": staticPicker{result: pickResult}}
	if backupURL != "" {
		runner.L1Failovers = map[string]plugin.L1FailOverer{"failover": backupFailover{next: "backup-pool"}}
	}
	client := transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: 2 * time.Second,
		AllowLoopback:  true,
	})
	return httpserver.NewWithOptions(runner, httpserver.Options{
		Plan:          holder,
		PlanRequired:  true,
		Client:        client,
		PlanRegistry:  planReg,
		PlanExecutors: executors,
	})
}

type backupFailover struct{ next string }

func (backupFailover) Close(context.Context) error { return nil }
func (f backupFailover) Failover(context.Context, plugin.FailoverInput) (plugin.FailoverResult, error) {
	return plugin.FailoverResult{NextPoolID: f.next}, nil
}

func TestPlanExecutorUnconfiguredFailsClosedWithoutUpstreamCall(t *testing.T) {
	t.Parallel()
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		upstreamCalls.Add(1)
	}))
	t.Cleanup(upstream.Close)

	rawPlan, err := plans.MarshalPrefillDecodeV1(plans.PrefillDecodeV1{
		SchemaVersion: plans.PlanPrefillDecodeV1,
		PoolID:        "pd-pool",
		Prefill:       plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "prefill-1", Generation: "g-pre"},
		Decode:        plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "decode-1", Generation: "g-dec"},
		Handoff:       plans.HandoffSpec{EngineProtocol: plans.EngineMockPDV1},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := buildPDTestServer(t, upstream.URL, upstream.URL, "", plugin.PickResult{
		CandidateID:   "prefill-1",
		PlanType:      plans.PlanPrefillDecodeV1,
		PlanVersion:   plans.PlanPrefillDecodeV1,
		ExecutionPlan: rawPlan,
	}, plans.DefaultRegistry(), nil)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://chat.example.test/v1/chat/completions",
		strings.NewReader(`{"model":"model-a"}`))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "plan_executor_unconfigured") {
		t.Fatalf("expected plan_executor_unconfigured, got %s", rec.Body.String())
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("upstream calls = %d, want 0", upstreamCalls.Load())
	}
}

func TestPlanExecutorRejectsUnauthorizedRoleEndpointBeforeExecution(t *testing.T) {
	t.Parallel()
	var execCalls atomic.Int64
	rawPlan, err := plans.MarshalPrefillDecodeV1(plans.PrefillDecodeV1{
		SchemaVersion: plans.PlanPrefillDecodeV1,
		PoolID:        "pd-pool",
		Prefill:       plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "prefill-1", Generation: "g-pre"},
		Decode:        plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "evil-decode", Generation: "g-evil"},
		Handoff:       plans.HandoffSpec{EngineProtocol: plans.EngineMockPDV1},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := buildPDTestServer(t, "http://127.0.0.1:1", "http://127.0.0.1:2", "", plugin.PickResult{
		CandidateID:   "prefill-1",
		PlanType:      plans.PlanPrefillDecodeV1,
		ExecutionPlan: rawPlan,
	}, plans.DefaultRegistry(), map[string]httpserver.PlanExecutor{
		plans.PlanPrefillDecodeV1: httpserver.PlanExecutorFunc(func(context.Context, httpserver.PlanExecutionRequest) (proxy.Result, error) {
			execCalls.Add(1)
			return proxy.Result{}, nil
		}),
	})

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://chat.example.test/v1/chat/completions",
		strings.NewReader(`{"model":"model-a"}`))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid_execution_plan") {
		t.Fatalf("expected invalid_execution_plan, got %s", rec.Body.String())
	}
	if execCalls.Load() != 0 {
		t.Fatalf("executor must not be invoked for unauthorized target, calls = %d", execCalls.Load())
	}
}

func TestRegisteredPlanExecutorRunsValidatedMultiStepPlanAndPreventsReplay(t *testing.T) {
	t.Parallel()
	var prefillCalls, decodeCalls, backupCalls atomic.Int64
	prefillSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		prefillCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"handoff":"tok-123"}`)
	}))
	t.Cleanup(prefillSrv.Close)
	decodeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		decodeCalls.Add(1)
		if r.Header.Get("X-Handoff") != "tok-123" {
			http.Error(w, "missing handoff", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chat-pd","choices":[{"message":{"content":"ok"}}]}`)
	}))
	t.Cleanup(decodeSrv.Close)
	backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		backupCalls.Add(1)
		_, _ = io.WriteString(w, `{"id":"backup"}`)
	}))
	t.Cleanup(backupSrv.Close)

	reg := plans.DefaultRegistry()
	if err := reg.RegisterEngine(plans.PlanPrefillDecodeV1, "custom-pd/v1"); err != nil {
		t.Fatal(err)
	}
	rawPlan, err := plans.MarshalPrefillDecodeV1(plans.PrefillDecodeV1{
		SchemaVersion: plans.PlanPrefillDecodeV1,
		PoolID:        "pd-pool",
		Prefill:       plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "prefill-1", Generation: "g-pre"},
		Decode:        plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "decode-1", Generation: "g-dec"},
		Handoff:       plans.HandoffSpec{EngineProtocol: "custom-pd/v1"},
	})
	if err != nil {
		t.Fatal(err)
	}

	var failDecode atomic.Bool
	server := buildPDTestServer(t, prefillSrv.URL, decodeSrv.URL, backupSrv.URL, plugin.PickResult{
		CandidateID:   "prefill-1",
		PlanType:      plans.PlanPrefillDecodeV1,
		PlanVersion:   plans.PlanPrefillDecodeV1,
		ExecutionPlan: rawPlan,
	}, reg, nil)
	if err := server.RegisterPlanExecutor(plans.PlanPrefillDecodeV1, httpserver.PlanExecutorFunc(
		func(ctx context.Context, req httpserver.PlanExecutionRequest) (proxy.Result, error) {
			pd := req.Validated.PrefillDecode
			preEp := req.AuthorizedEndpoints[pd.Prefill.EndpointID]
			decEp := req.AuthorizedEndpoints[pd.Decode.EndpointID]
			if !req.Revalidate(preEp.ID, preEp.Generation) || !req.Revalidate(decEp.ID, decEp.Generation) {
				return proxy.Result{Evidence: attempt.Classify(false, attempt.ErrTargetChanged)}, attempt.ErrTargetRejected
			}
			preReq, err := http.NewRequestWithContext(ctx, http.MethodPost, preEp.Address+"/prefill", strings.NewReader(string(req.Body)))
			if err != nil {
				return proxy.Result{}, err
			}
			preResp, preEv, err := req.Client.Execute(ctx, transport.Attempt{
				Request:          preReq,
				TargetID:         preEp.ID,
				TargetGeneration: preEp.Generation,
				Revalidate:       req.Revalidate,
			})
			if err != nil {
				return proxy.Result{Evidence: preEv}, err
			}
			var preBody struct {
				Handoff string `json:"handoff"`
			}
			_ = json.NewDecoder(preResp.Body).Decode(&preBody)
			_ = preResp.Body.Close()

			if failDecode.Load() {
				// Prefill already sent; decode failure must not trigger failover replay.
				return proxy.Result{
					Evidence: attempt.Evidence{
						SendEvidence: plugin.SendEvidence{State: plugin.SendStateSent, AllStepsNotSent: false},
					},
				}, errors.New("decode failed after prefill")
			}

			decReq, err := http.NewRequestWithContext(ctx, http.MethodPost, decEp.Address+"/v1/chat/completions", strings.NewReader(string(req.Body)))
			if err != nil {
				return proxy.Result{}, err
			}
			decReq.Header.Set("Content-Type", "application/json")
			decReq.Header.Set("X-Handoff", preBody.Handoff)
			decResp, decEv, err := req.Client.Execute(ctx, transport.Attempt{
				Request:          decReq,
				TargetID:         decEp.ID,
				TargetGeneration: decEp.Generation,
				Revalidate:       req.Revalidate,
				Credential:       req.Credential,
				CallerAuthFields: req.CallerAuthFields,
			})
			if err != nil {
				return proxy.Result{Evidence: decEv}, err
			}
			defer func() { _ = decResp.Body.Close() }()
			payload, err := io.ReadAll(decResp.Body)
			if err != nil {
				return proxy.Result{Evidence: decEv}, err
			}
			req.ResponseWriter.Header().Set("Content-Type", "application/json")
			req.ResponseWriter.WriteHeader(decResp.StatusCode)
			_, _ = req.ResponseWriter.Write(payload)
			return proxy.Result{Committed: true, Evidence: decEv}, nil
		},
	)); err != nil {
		t.Fatal(err)
	}

	// 1. Happy path: prefill -> handoff -> decode succeeds through host transport.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://chat.example.test/v1/chat/completions",
		strings.NewReader(`{"model":"model-a"}`))
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "chat-pd") {
		t.Fatalf("happy path status = %d body=%s", rec.Code, rec.Body.String())
	}
	if prefillCalls.Load() != 1 || decodeCalls.Load() != 1 || backupCalls.Load() != 0 {
		t.Fatalf("calls prefill=%d decode=%d backup=%d", prefillCalls.Load(), decodeCalls.Load(), backupCalls.Load())
	}

	// 2. Partial failure after prefill sent: must never replay to backup pool.
	failDecode.Store(true)
	req2 := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "http://chat.example.test/v1/chat/completions",
		strings.NewReader(`{"model":"model-a"}`))
	rec2 := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadGateway {
		t.Fatalf("partial failure status = %d body=%s", rec2.Code, rec2.Body.String())
	}
	if prefillCalls.Load() != 2 || backupCalls.Load() != 0 {
		t.Fatalf("must not replay after prefill sent: prefill=%d backup=%d", prefillCalls.Load(), backupCalls.Load())
	}
}
