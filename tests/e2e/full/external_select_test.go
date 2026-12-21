package full_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

type selectorServer struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL1Server
	selected atomic.Value
	seen     atomic.Int32
}

func (*selectorServer) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "selector", Version: "v1", ImplementationId: "example/selector/1", Category: "l1", Runtime: "grpc", Stages: []string{"Select"}, ContractVersion: "inferbraid.plugin.v1"}, nil
}
func (*selectorServer) ValidateConfig(context.Context, *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}
func (s *selectorServer) Select(_ context.Context, in *pluginv1.L1DecisionRequest) (*pluginv1.SelectResponse, error) {
	if in.GetCall().GetMode() == "live" && in.GetRequestId() != "" && in.GetSubject() == nil && len(in.GetAttrs()) == 0 && len(in.GetCandidates()) == 1 && in.GetCandidates()[0].GetId() == "pool-a" && len(in.GetCandidates()[0].GetAttrs()) == 1 && in.GetCandidates()[0].GetAttrs()["capacity"] == "30" {
		s.seen.Add(1)
	}
	return &pluginv1.SelectResponse{CandidateId: s.selected.Load().(string)}, nil
}

func TestRestrictedSelect(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}
	dir := t.TempDir()
	socket := filepath.Join(dir, "selector.sock")
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	selector := &selectorServer{}
	server := grpc.NewServer()
	pluginv1.RegisterPluginInfoServer(server, selector)
	pluginv1.RegisterL1Server(server, selector)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	catalog := filepath.Join(dir, "plugins.json")
	raw, err := json.Marshal([]map[string]any{{"name": "selector", "version": "v1", "implementationId": "example/selector/1", "category": "l1", "stages": []string{"Select"}, "socket": socket}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	p := startFullProcess(t, tempStore(t), func(opt *app.ServeOptions) { opt.PluginCatalogFile = catalog })
	defer p.stop(t)
	first, second := mockopenai.New(), mockopenai.New()
	a, b := startMock(t, first), startMock(t, second)
	client := &http.Client{Timeout: 5 * time.Second}
	set := putFullDeclarations(t, client, p.admin, a, b, "self_hosted")
	ns := p.admin + "/admin/v1/namespaces/default"
	rev := putDeclaration(t, client, ns+"/plugins/selector/versions/v1", "", adminv1.PluginVersionSpec{Category: "l1", Carrier: "grpc", ImplementationID: "example/selector/1", Stages: []string{"Select"}})
	set.poolA = putDeclaration(t, client, ns+"/pools/pool-a", set.poolA, adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamModel: "mock-a", UpstreamAuth: "none",
		Capabilities:    map[string]string{"operation": "openai.chat", "capacity": "30", "cost_units": "invalid", "private": "hidden"},
		StaticEndpoints: []adminv1.Endpoint{{ID: "a", Generation: "1", Address: a, Selectable: true}},
	})
	set.route = putDeclaration(t, client, ns+"/entries/chat/routes/mock-gpt", set.route, adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat", Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}, {Pool: "pool-b", Weight: 0}},
		L1Pipeline: adminv1.StagePipeline{Select: []adminv1.PluginMount{{Active: "selector@v1"}}},
	})
	result := adminRequest(t, client, http.MethodPost, p.admin+"/admin/v1/releases", "", adminv1.ReleaseRequest{RequestID: "selector", ReleaseGroup: fullGroup, Selections: append(selections(set), adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: "selector@v1", Revision: rev})})
	defer result.Body.Close()
	var release adminv1.Release
	if err := json.NewDecoder(result.Body).Decode(&release); err != nil || result.StatusCode != 202 {
		t.Fatalf("release %d %+v err %v", result.StatusCode, release, err)
	}
	waitAdmitted(t, client, p.admin, release.CandidateRevision)
	for _, id := range []string{"", "pool-b", "unknown", "pool-a"} {
		selector.selected.Store(id)
		resp := chat(t, client, p.dataURL)
		_ = resp.Body.Close()
		if (id == "pool-a") != (resp.StatusCode == http.StatusOK) || second.ChatRequests.Load() != 0 || (id != "pool-a" && first.ChatRequests.Load() != 0) {
			t.Fatalf("id %q status %d", id, resp.StatusCode)
		}
	}
	if selector.seen.Load() != 4 || first.ChatRequests.Load() != 1 {
		t.Fatalf("projected %d sent %d", selector.seen.Load(), first.ChatRequests.Load())
	}
}
