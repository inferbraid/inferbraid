package full_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

type testExternalPicker struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL2Server
	sawAggregated atomic.Bool
	emitPDPlan    atomic.Bool
}

func (*testExternalPicker) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{
		Name: "demo-pick", Version: "v1", ImplementationId: "example/picker/1",
		Category: "l2", Runtime: "grpc", Stages: []string{"Pick"},
		ContractVersion: "inferbraid.plugin.v1", CarrierVersion: "inferbraid.plugin.v1",
	}, nil
}

func (*testExternalPicker) ValidateConfig(_ context.Context, req *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	var cfg struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(req.GetConfig(), &cfg); err != nil || cfg.Mode == "" {
		return &pluginv1.ValidateConfigResponse{Ok: false, Reason: "mode required"}, nil
	}
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (p *testExternalPicker) Pick(_ context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error) {
	if len(req.GetAggregatedScores()) > 0 {
		p.sawAggregated.Store(true)
	}
	if p.emitPDPlan.Load() {
		raw, err := plans.MarshalPrefillDecodeV1(plans.PrefillDecodeV1{
			SchemaVersion: plans.PlanPrefillDecodeV1,
			PoolID:        req.GetPoolId(),
			Prefill:       plans.RoleBinding{Role: plans.RolePrefill, EndpointID: "first", Generation: "1"},
			Decode:        plans.RoleBinding{Role: plans.RoleDecode, EndpointID: "preferred", Generation: "1"},
			Handoff:       plans.HandoffSpec{EngineProtocol: plans.EngineMockPDV1},
		})
		if err != nil {
			return nil, err
		}
		return &pluginv1.PickResponse{
			CandidateId:   "first",
			PlanType:      plans.PlanPrefillDecodeV1,
			PlanVersion:   plans.PlanPrefillDecodeV1,
			ExecutionPlan: raw,
		}, nil
	}
	bestID := req.GetCandidates()[0].GetId()
	bestScore := -1.0
	for _, s := range req.GetAggregatedScores() {
		if s.GetScore() > bestScore {
			bestScore = s.GetScore()
			bestID = s.GetCandidateId()
		}
	}
	return &pluginv1.PickResponse{
		CandidateId: bestID,
		PlanType:    plans.PlanHTTPSingleEndpointV1,
		PlanVersion: plans.PlanHTTPSingleEndpointV1,
	}, nil
}

func TestExternalProtobufL2PickWithAggregatedScoresAndPlanFailClosed(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}

	dir := t.TempDir()
	scoreSocket := filepath.Join(dir, "score.sock")
	pickSocket := filepath.Join(dir, "pick.sock")
	scorer, picker := &testScorer{}, &testExternalPicker{}
	serveProtoPlugin(t, scoreSocket, func(server *grpc.Server) {
		pluginv1.RegisterPluginInfoServer(server, scorer)
		pluginv1.RegisterL2Server(server, scorer)
	})
	serveProtoPlugin(t, pickSocket, func(server *grpc.Server) {
		pluginv1.RegisterPluginInfoServer(server, picker)
		pluginv1.RegisterL2Server(server, picker)
	})

	catalogFile := filepath.Join(dir, "plugins.json")
	raw, err := json.Marshal([]map[string]any{{
		"name": "demo-score", "version": "v1", "implementationId": "example/scorer/1",
		"category": "l2", "stages": []string{"Score"}, "socket": scoreSocket,
	}, {
		"name": "demo-pick", "version": "v1", "implementationId": "example/picker/1",
		"category": "l2", "stages": []string{"Pick"}, "socket": pickSocket,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalogFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	process := startFullProcess(t, tempStore(t), func(opt *app.ServeOptions) {
		opt.DevelopmentPlugins = true
		opt.PluginCatalogFile = catalogFile
	})
	t.Cleanup(func() { process.stop(t) })

	first, preferred := mockopenai.New(), mockopenai.New()
	firstURL, preferredURL := startMock(t, first), startMock(t, preferred)
	client := &http.Client{Timeout: 5 * time.Second}
	set := putFullDeclarations(t, client, process.admin, firstURL, preferredURL, "self_hosted")
	baseline := publishPlan(t, client, process.admin, "grpc-pick-baseline", "", set)
	waitAdmitted(t, client, process.admin, baseline.CandidateRevision)

	const ns = "/admin/v1/namespaces/default"
	scoreRev := putDeclaration(t, client, process.admin+ns+"/plugins/demo-score/versions/v1", "", adminv1.PluginVersionSpec{
		Category: "l2", Carrier: "grpc", ImplementationID: "example/scorer/1", Stages: []string{"Score"},
	})
	pickRev := putDeclaration(t, client, process.admin+ns+"/plugins/demo-pick/versions/v1", "", adminv1.PluginVersionSpec{
		Category: "l2", Carrier: "grpc", ImplementationID: "example/picker/1", Stages: []string{"Pick"},
	})
	set.poolA = putDeclaration(t, client, process.admin+ns+"/pools/pool-a", set.poolA, adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamAuth: "none",
		Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: []adminv1.Endpoint{
			{ID: "first", Generation: "1", Address: firstURL, Selectable: true, Capabilities: map[string]string{"role": "prefill"}},
			{ID: "preferred", Generation: "1", Address: preferredURL, Selectable: true, Capabilities: map[string]string{"role": "decode"}},
		},
		L2Pipeline: adminv1.StagePipeline{
			Score: []adminv1.PluginMount{{Active: "demo-score@v1", Config: json.RawMessage(`{"endpoint":"preferred","weight":1}`)}},
			Pick:  []adminv1.PluginMount{{Active: "demo-pick@v1", Config: json.RawMessage(`{"mode":"highest"}`)}},
		},
	})
	sel := append(selections(set),
		adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: "demo-score@v1", Revision: scoreRev},
		adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: "demo-pick@v1", Revision: pickRev},
	)
	relResp := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "", adminv1.ReleaseRequest{
		RequestID: "grpc-pick-release", ReleaseGroup: fullGroup,
		BaseRevision: baseline.CandidateRevision, Selections: sel,
	})
	var rel adminv1.Release
	if err := json.NewDecoder(relResp.Body).Decode(&rel); err != nil {
		t.Fatal(err)
	}
	_ = relResp.Body.Close()
	if relResp.StatusCode != http.StatusAccepted {
		t.Fatalf("submit release status = %d release=%+v", relResp.StatusCode, rel)
	}
	waitAdmitted(t, client, process.admin, rel.CandidateRevision)

	// 1. External L2.Pick receives aggregated_scores from L2.Score and routes to preferred.
	resp := chat(t, client, process.dataURL)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !picker.sawAggregated.Load() {
		t.Fatal("external L2.Pick did not receive aggregated_scores from prior L2.Score")
	}
	if preferred.ChatRequests.Load() != 1 || first.ChatRequests.Load() != 0 {
		t.Fatalf("calls preferred=%d first=%d, want 1 and 0", preferred.ChatRequests.Load(), first.ChatRequests.Load())
	}

	// 2. When L2.Pick emits prefill-decode/v1 without a registered PlanExecutor, gateway fails closed with zero upstream calls.
	picker.emitPDPlan.Store(true)
	resp2 := chat(t, client, process.dataURL)
	var bodyBuf bytes.Buffer
	_, _ = bodyBuf.ReadFrom(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusServiceUnavailable || !strings.Contains(bodyBuf.String(), "plan_executor_unconfigured") {
		t.Fatalf("status=%d body=%s, want 503 plan_executor_unconfigured", resp2.StatusCode, bodyBuf.String())
	}
	if preferred.ChatRequests.Load() != 1 || first.ChatRequests.Load() != 0 {
		t.Fatalf("fail-closed PD plan must not send upstream traffic: preferred=%d first=%d", preferred.ChatRequests.Load(), first.ChatRequests.Load())
	}
}
