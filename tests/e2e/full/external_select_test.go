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
	filtered atomic.Int32
	fallback atomic.Int32
	timedOut chan struct{}
	stop     func()
	seen     atomic.Int32
}

func (*selectorServer) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "selector", Version: "v1", ImplementationId: "example/selector/1", Category: "l1", Runtime: "grpc", Stages: []string{"Filter", "Select"}, ContractVersion: "inferbraid.plugin.v1"}, nil
}
func (*selectorServer) ValidateConfig(context.Context, *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}
func (s *selectorServer) Filter(_ context.Context, in *pluginv1.L1DecisionRequest) (*pluginv1.FilterResponse, error) {
	if len(in.GetCandidates()) == 2 && in.GetCandidates()[0].GetId() != in.GetCandidates()[1].GetId() {
		s.filtered.Add(1)
	}
	return &pluginv1.FilterResponse{CandidateIds: []string{testEndpointConfig(in.GetConfig())}}, nil
}

func (s *selectorServer) Select(ctx context.Context, in *pluginv1.L1DecisionRequest) (*pluginv1.SelectResponse, error) {
	if in.GetCall().GetMode() != "live" || in.GetRequestId() == "" || in.GetSubject() != nil || len(in.GetAttrs()) != 0 || len(in.GetCandidates()) != 1 {
		return &pluginv1.SelectResponse{}, nil
	}
	candidate := in.GetCandidates()[0]
	expected := testEndpointConfig(in.GetConfig())
	if candidate.GetId() != expected {
		return &pluginv1.SelectResponse{}, nil
	}
	hints := candidate.GetAttrs()
	if (expected == "pool-a" && (len(hints) != 1 || hints["capacity"] != "30")) || (expected == "pool-b" && len(hints) != 0) {
		return &pluginv1.SelectResponse{}, nil
	}
	s.seen.Add(1)
	id := s.selected.Load().(string)
	switch id {
	case "timeout":
		<-ctx.Done()
		s.timedOut <- struct{}{}
		return nil, ctx.Err()
	case "disconnect":
		go s.stop()
		<-ctx.Done()
		return nil, ctx.Err()
	case "excluded":
		id = map[string]string{"pool-a": "pool-b", "pool-b": "pool-a"}[expected]
	case "fallback":
		if _, ok := hints["cost_units"]; !ok {
			s.fallback.Add(1)
			id = candidate.GetId()
		}
	}
	return &pluginv1.SelectResponse{CandidateId: id}, nil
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
	server := grpc.NewServer()
	selector := &selectorServer{timedOut: make(chan struct{}, 2), stop: server.Stop}
	pluginv1.RegisterPluginInfoServer(server, selector)
	pluginv1.RegisterL1Server(server, selector)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	catalog := filepath.Join(dir, "plugins.json")
	raw, err := developmentCatalog([]map[string]any{{"name": "selector", "version": "v1", "implementationId": "example/selector/1", "category": "l1", "stages": []string{"Filter", "Select"}, "socket": socket}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalog, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Run("zero-weight", func(t *testing.T) {
		runSelector(t, catalog, selector, "pool-a", false, false)
	})
	selector.selected.Store("fallback")
	t.Run("concurrent", func(t *testing.T) {
		for _, pool := range []string{"pool-a", "pool-b"} {
			t.Run(pool, func(t *testing.T) { t.Parallel(); runSelector(t, catalog, selector, pool, true, true) })
		}
	})
	if selector.fallback.Load() != 2 || selector.filtered.Load() != 2 {
		t.Fatalf("fallback %d filtered %d", selector.fallback.Load(), selector.filtered.Load())
	}
	t.Run("filtered", func(t *testing.T) { runSelector(t, catalog, selector, "pool-a", true, false) })
}

func runSelector(t *testing.T, catalog string, selector *selectorServer, pool string, filtered, fallback bool) {
	t.Helper()
	p := startFullProcess(t, tempStore(t), func(opt *app.ServeOptions) { opt.DevelopmentPlugins = true; opt.PluginCatalogFile = catalog })
	defer p.stop(t)
	first, second := mockopenai.New(), mockopenai.New()
	a, b := startMock(t, first), startMock(t, second)
	client := &http.Client{Timeout: 5 * time.Second}
	set := putFullDeclarations(t, client, p.admin, a, b, "self_hosted")
	ns := p.admin + "/admin/v1/namespaces/default"
	rev := putDeclaration(t, client, ns+"/plugins/selector/versions/v1", "", adminv1.PluginVersionSpec{Category: "l1", Carrier: "grpc", ImplementationID: "example/selector/1", Stages: []string{"Filter", "Select"}})
	set.poolA = putDeclaration(t, client, ns+"/pools/pool-a", set.poolA, adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamModel: "mock-a", UpstreamAuth: "none",
		Capabilities:    map[string]string{"operation": "openai.chat", "capacity": "30", "cost_units": "invalid", "private": "hidden"},
		StaticEndpoints: []adminv1.Endpoint{{ID: "a", Generation: "1", Address: a, Selectable: true}},
	})
	cfg := json.RawMessage(`{"endpoint":"` + pool + `"}`)
	pipeline := adminv1.StagePipeline{Select: []adminv1.PluginMount{{Active: "selector@v1", Config: cfg, TimeoutMillis: 200}}}
	var weight int32
	if filtered {
		weight = 50
		pipeline.Filter = []adminv1.PluginMount{{Active: "selector@v1", Config: cfg}}
	}
	set.route = putDeclaration(t, client, ns+"/entries/chat/routes/mock-gpt", set.route, adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat", Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100 - weight}, {Pool: "pool-b", Weight: weight}},
		L1Pipeline: pipeline,
	})
	result := adminRequest(t, client, http.MethodPost, p.admin+"/admin/v1/releases", "", adminv1.ReleaseRequest{RequestID: "selector", ReleaseGroup: fullGroup, Selections: append(selections(set), adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: "selector@v1", Revision: rev})})
	defer result.Body.Close()
	var release adminv1.Release
	if err := json.NewDecoder(result.Body).Decode(&release); err != nil || result.StatusCode != 202 {
		t.Fatalf("release %d %+v err %v", result.StatusCode, release, err)
	}
	waitAdmitted(t, client, p.admin, release.CandidateRevision)
	check := func(success bool) {
		t.Helper()
		beforeA, beforeB := first.ChatRequests.Load(), second.ChatRequests.Load()
		resp := chat(t, client, p.dataURL)
		_ = resp.Body.Close()
		if success {
			if pool == "pool-a" {
				beforeA++
			} else {
				beforeB++
			}
		}
		if (resp.StatusCode == http.StatusOK) != success || first.ChatRequests.Load() != beforeA || second.ChatRequests.Load() != beforeB {
			t.Fatalf("pool %s selection %v status %d sent %d/%d", pool, selector.selected.Load(), resp.StatusCode, first.ChatRequests.Load(), second.ChatRequests.Load())
		}
	}
	if fallback {
		check(true)
		return
	}
	before := selector.seen.Load()
	for _, id := range []string{"", "excluded", "unknown", "pool-a", "timeout"} {
		selector.selected.Store(id)
		check(id == "pool-a")
	}
	if selector.seen.Load()-before != 5 {
		t.Fatalf("projected %d", selector.seen.Load()-before)
	}
	select {
	case <-selector.timedOut:
	case <-time.After(time.Second):
		t.Fatal("timeout did not cancel Select")
	}
	if filtered {
		selector.selected.Store("disconnect")
		check(false)
		if selector.seen.Load()-before != 6 {
			t.Fatal("disconnect outside Select")
		}
	}
}
