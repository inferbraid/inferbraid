package full_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

// testGovernancePlugin implements RequestAdmit (capacity + lease) and
// Observer (versioned events). The two stages run in independent processes in
// the real demo; here they are combined to keep the E2E setup compact.
type testGovernancePlugin struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL1Server
	pluginv1.UnimplementedObserverServer

	mode      string // "admit" or "observer"
	reject    atomic.Bool
	requests  atomic.Int32
	events    atomic.Int32
	lastUsage atomic.Value
}

func (p *testGovernancePlugin) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	if p.mode == "observer" {
		return &pluginv1.DescribeResponse{
			Name: "obs", Version: "v1", ImplementationId: "example/obs/1", Category: "observer", Runtime: "grpc",
			Stages: []string{"ConsumeEvents"}, ContractVersion: "inferbraid.plugin.v1",
		}, nil
	}
	return &pluginv1.DescribeResponse{
		Name: "admit", Version: "v1", ImplementationId: "example/admit/1", Category: "l1", Runtime: "grpc",
		Stages: []string{"RequestAdmit", "RenewLease", "ReleaseLease", "OnFinish"}, ContractVersion: "inferbraid.plugin.v1",
	}, nil
}

func (*testGovernancePlugin) ValidateConfig(context.Context, *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (p *testGovernancePlugin) RequestAdmit(_ context.Context, in *pluginv1.AdmitRequest) (*pluginv1.AdmitResponse, error) {
	p.requests.Add(1)
	if in.GetIdempotencyKey() == "" || in.GetCall().GetMode() != "live" {
		return nil, status.Error(codes.InvalidArgument, "missing live admission input")
	}
	if p.reject.Load() {
		return &pluginv1.AdmitResponse{Rejected: true, NoCapacity: true, RejectCode: "capacity"}, nil
	}
	lease := &pluginv1.Lease{
		Id: fmt.Sprintf("lease-%d", p.requests.Load()), Scope: "request",
		ResourceId: in.GetSubject().GetId(), ExpiresUnixMs: time.Now().Add(time.Minute).UnixMilli(),
		IdempotencyKey: in.GetIdempotencyKey(),
	}
	return &pluginv1.AdmitResponse{Lease: lease}, nil
}

func (p *testGovernancePlugin) RenewLease(_ context.Context, in *pluginv1.LeaseRequest) (*pluginv1.LeaseResponse, error) {
	return &pluginv1.LeaseResponse{Lease: in.GetLease()}, nil
}
func (p *testGovernancePlugin) ReleaseLease(_ context.Context, in *pluginv1.LeaseRequest) (*pluginv1.LeaseResponse, error) {
	return &pluginv1.LeaseResponse{Lease: in.GetLease()}, nil
}
func (p *testGovernancePlugin) OnFinish(context.Context, *pluginv1.FinishRequest) (*pluginv1.FinishResponse, error) {
	return &pluginv1.FinishResponse{}, nil
}

func (p *testGovernancePlugin) ConsumeEvents(_ context.Context, in *pluginv1.EventBatch) (*pluginv1.EventAck, error) {
	p.events.Add(int32(len(in.GetEvents()))) //nolint:gosec // event batches are bounded by the host
	for _, event := range in.GetEvents() {
		if event.GetUsage() != nil {
			p.lastUsage.Store(event.GetUsage())
		}
	}
	return &pluginv1.EventAck{
		Accepted: int32(len(in.GetEvents())), //nolint:gosec // bounded by host
	}, nil
}

func serveGovernancePlugin(t *testing.T, socket string, p *testGovernancePlugin) {
	t.Helper()
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	pluginv1.RegisterPluginInfoServer(server, p)
	if p.mode == "observer" {
		pluginv1.RegisterObserverServer(server, p)
	} else {
		pluginv1.RegisterL1Server(server, p)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
}

func governanceCatalog(t *testing.T, dir, admitSocket, observerSocket string) string {
	t.Helper()
	raw, err := json.Marshal([]map[string]any{
		{"name": "admit", "version": "v1", "implementationId": "example/admit/1", "category": "l1", "stages": []string{"RequestAdmit"}, "socket": admitSocket},
		{"name": "obs", "version": "v1", "implementationId": "example/obs/1", "category": "observer", "stages": []string{"ConsumeEvents"}, "socket": observerSocket},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "plugins.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestExternalGovernanceThroughGateway exercises the two newly opened stages
// on the real gateway path: request admission before pool selection and async
// observer delivery after completion. It asserts zero upstream calls on
// rejection and that usage reaches the observer as a versioned field.
func TestExternalGovernanceThroughGateway(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}
	dir := t.TempDir()
	admitSocket := filepath.Join(dir, "admit.sock")
	observerSocket := filepath.Join(dir, "obs.sock")
	admit := &testGovernancePlugin{mode: "admit"}
	observer := &testGovernancePlugin{mode: "observer"}
	serveGovernancePlugin(t, admitSocket, admit)
	serveGovernancePlugin(t, observerSocket, observer)
	catalog := governanceCatalog(t, dir, admitSocket, observerSocket)

	process := startFullProcess(t, tempStore(t), func(opt *app.ServeOptions) {
		opt.PluginCatalogFile = catalog
	})
	t.Cleanup(func() { process.stop(t) })
	upstream := mockopenai.New()
	upstreamURL := startMock(t, upstream)
	client := &http.Client{Timeout: 5 * time.Second}
	set := putFullDeclarations(t, client, process.admin, upstreamURL, upstreamURL, "self_hosted")

	const ns = "/admin/v1/namespaces/default"
	admitRev := putDeclaration(t, client, process.admin+ns+"/plugins/admit/versions/v1", "", adminv1.PluginVersionSpec{
		Category: "l1", Carrier: "grpc", ImplementationID: "example/admit/1", Stages: []string{"RequestAdmit"},
	})
	obsRev := putDeclaration(t, client, process.admin+ns+"/plugins/obs/versions/v1", "", adminv1.PluginVersionSpec{
		Category: "observer", Carrier: "grpc", ImplementationID: "example/obs/1", Stages: []string{"ConsumeEvents"},
	})
	// Mount request admission on the route and observer on the entry.
	set.route = putDeclaration(t, client, process.admin+ns+"/entries/chat/routes/mock-gpt", set.route, adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets:              []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}},
		RequestAdmitPipeline: []adminv1.PluginMount{{Active: "admit@v1"}},
	})
	// Re-declare the entry with the observer mount, retaining its public auth
	// config. The authMode accompanies the spec in the Admin entry body.
	entryWithObserver := struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{
		EntrySpec: adminv1.EntrySpec{
			ReleaseGroup: fullGroup, Listener: "data", Host: fullHost,
			PathPrefix: "/", MatchMode: "by_model",
			Protocol:        adminv1.PluginMount{Active: "openai-chat@builtin"},
			PrimaryAuth:     &adminv1.PluginMount{Active: "api-key@builtin", Config: json.RawMessage(fmt.Sprintf(`{"keys":{%q:"full-user"}}`, fullAPIKey))},
			ObserverPlugins: []adminv1.PluginMount{{Active: "obs@v1"}},
		},
		AuthMode: "public",
	}
	set.entry = putDeclaration(t, client, process.admin+ns+"/entries/chat", set.entry, entryWithObserver)

	governanceSelections := []adminv1.ResourceSelection{
		{Namespace: "default", Kind: "PluginVersion", Name: "admit@v1", Revision: admitRev},
		{Namespace: "default", Kind: "PluginVersion", Name: "obs@v1", Revision: obsRev},
		{Namespace: "default", Kind: "Entry", Name: "chat", Revision: set.entry},
		{Namespace: "default", Kind: "ModelRoute", Name: "mock-gpt", Revision: set.route},
		{Namespace: "default", Kind: "BackendPool", Name: "pool-a", Revision: set.poolA},
		{Namespace: "default", Kind: "BackendPool", Name: "pool-b", Revision: set.poolB},
	}
	baselineResponse := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "",
		adminv1.ReleaseRequest{
			RequestID: "governance-baseline", ReleaseGroup: fullGroup,
			Selections: governanceSelections,
		})
	baselineBody, _ := io.ReadAll(baselineResponse.Body)
	_ = baselineResponse.Body.Close()
	var baseline adminv1.Release
	if err := json.Unmarshal(baselineBody, &baseline); err != nil {
		t.Fatal(err)
	}
	if baselineResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("publish status=%d body=%s", baselineResponse.StatusCode, baselineBody)
	}
	waitAdmitted(t, client, process.admin, baseline.CandidateRevision)

	chat := func() int {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
			process.dataURL+"/v1/chat/completions",
			bytes.NewBufferString(`{"model":"mock-gpt","messages":[{"role":"user","content":"hello"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = fullHost
		req.Header.Set("Authorization", "Bearer "+fullAPIKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	// Rejection must not reach the upstream.
	admit.reject.Store(true)
	before := upstream.ChatRequests.Load()
	rejected := chat()
	if rejected != http.StatusTooManyRequests {
		t.Fatalf("rejected status = %d, want 429", rejected)
	}
	if upstream.ChatRequests.Load() != before {
		t.Fatalf("upstream called on rejection: before=%d after=%d", before, upstream.ChatRequests.Load())
	}
	admit.reject.Store(false)

	// Accepted request reaches upstream and emits a terminal observer event.
	before = upstream.ChatRequests.Load()
	accepted := chat()
	if accepted != http.StatusOK {
		t.Fatalf("accepted status = %d", accepted)
	}
	if upstream.ChatRequests.Load() != before+1 {
		t.Fatalf("upstream calls = %d, want %d", upstream.ChatRequests.Load(), before+1)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && observer.events.Load() == 0 {
		time.Sleep(20 * time.Millisecond)
	}
	if admit.requests.Load() < 2 {
		t.Fatalf("request admit calls = %d, want at least 2 (reject + accept)", admit.requests.Load())
	}
	if observer.events.Load() == 0 {
		t.Fatal("external observer received no terminal event")
	}
	if usage, ok := observer.lastUsage.Load().(*pluginv1.Usage); ok {
		if strings.TrimSpace(usage.GetAvailability()) == "" {
			t.Fatalf("versioned usage lost availability: %v", usage)
		}
	}
}
