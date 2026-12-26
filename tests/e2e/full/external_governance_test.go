package full_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

type testGovernancePlugin struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL1Server
	pluginv1.UnimplementedObserverServer

	mode     string
	version  string
	socket   string
	requests atomic.Int32
	events   chan *pluginv1.Event
}

func (p *testGovernancePlugin) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	if p.mode == "observer" {
		return &pluginv1.DescribeResponse{
			Name: "obs", Version: "v1", ImplementationId: "example/obs/1", Category: "observer", Runtime: "grpc",
			Stages: []string{"ConsumeEvents"}, ContractVersion: "inferbraid.plugin.v1",
		}, nil
	}
	return &pluginv1.DescribeResponse{
		Name: "admit", Version: "v" + p.version, ImplementationId: "example/admit/" + p.version, Category: "l1", Runtime: "grpc",
		Stages: []string{"RequestAdmit", "RenewLease", "ReleaseLease", "OnFinish"}, ContractVersion: "inferbraid.plugin.v1",
	}, nil
}

func (*testGovernancePlugin) ValidateConfig(context.Context, *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (p *testGovernancePlugin) RequestAdmit(_ context.Context, in *pluginv1.AdmitRequest) (*pluginv1.AdmitResponse, error) {
	id := fmt.Sprintf("v%s-%d", p.version, p.requests.Add(1))
	fmt.Println("admit", id)
	if in.GetSubject().GetId() != "full-user" || in.GetSubject().GetAuthDomain() != "domain-a" || len(in.GetAttrs()) != 1 || in.GetAttrs()["tier"] != "gold" || strings.Contains(in.String(), fullAPIKey) {
		return nil, status.Error(codes.InvalidArgument, "invalid admission projection")
	}
	if in.GetIdempotencyKey() == "" || in.GetCall().GetMode() != "live" {
		return nil, status.Error(codes.InvalidArgument, "missing live admission input")
	}
	if _, err := os.Stat(p.socket + ".reject"); err == nil {
		return &pluginv1.AdmitResponse{Rejected: true, NoCapacity: true, RejectCode: "capacity"}, nil
	}
	lease := &pluginv1.Lease{
		Id: id, Scope: "request",
		ResourceId: in.GetSubject().GetId(), ExpiresUnixMs: time.Now().Add(3 * time.Second).UnixMilli(),
		IdempotencyKey: in.GetIdempotencyKey(),
	}
	return &pluginv1.AdmitResponse{Lease: lease}, nil
}

func (p *testGovernancePlugin) RenewLease(_ context.Context, in *pluginv1.LeaseRequest) (*pluginv1.LeaseResponse, error) {
	fmt.Println("renew", in.GetLease().GetId())
	in.GetLease().ExpiresUnixMs = time.Now().Add(3 * time.Second).UnixMilli()
	return &pluginv1.LeaseResponse{Lease: in.GetLease()}, nil
}
func (p *testGovernancePlugin) ReleaseLease(_ context.Context, in *pluginv1.LeaseRequest) (*pluginv1.LeaseResponse, error) {
	fmt.Println("release", in.GetLease().GetId())
	return &pluginv1.LeaseResponse{Lease: in.GetLease()}, nil
}
func (p *testGovernancePlugin) OnFinish(_ context.Context, in *pluginv1.FinishRequest) (*pluginv1.FinishResponse, error) {
	fmt.Println("finish", in.GetLease().GetId(), in.GetReason())
	return &pluginv1.FinishResponse{}, nil
}

func (p *testGovernancePlugin) ConsumeEvents(_ context.Context, in *pluginv1.EventBatch) (*pluginv1.EventAck, error) {
	var accepted int32
	for _, event := range in.GetEvents() {
		accepted++
		p.events <- event
	}
	return &pluginv1.EventAck{
		Accepted: accepted,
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

// TestAdmissionProcess is re-executed once per installed version.
func TestAdmissionProcess(t *testing.T) {
	socket := os.Getenv("IB_ADMIT_TEST_SOCKET")
	if socket == "" {
		t.Skip("subprocess only")
	}
	serveGovernancePlugin(t, socket, &testGovernancePlugin{mode: "admit", socket: socket, version: os.Getenv("IB_ADMIT_TEST_VERSION")})
	<-t.Context().Done()
}

func startAdmissionProcess(t *testing.T, socket, version string) func() {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(socket + ".log")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	cmd := exec.CommandContext(t.Context(), path, "-test.run=^TestAdmissionProcess$") //nolint:gosec // re-execute this test binary
	cmd.Env = append(os.Environ(), "IB_ADMIT_TEST_SOCKET="+socket, "IB_ADMIT_TEST_VERSION="+version)
	cmd.Stdout, cmd.Stderr = log, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}
	t.Cleanup(stop)
	awaitGovernance(t, func() bool { _, err := os.Stat(socket); return err == nil })
	return stop
}

func awaitGovernance(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("governance condition timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func governanceCatalog(t *testing.T, dir, admitSocket, observerSocket string) string {
	t.Helper()
	raw, err := json.Marshal([]map[string]any{
		{"name": "admit", "version": "v1", "implementationId": "example/admit/1", "category": "l1", "stages": []string{"RequestAdmit"}, "socket": admitSocket},
		{"name": "admit", "version": "v2", "implementationId": "example/admit/2", "category": "l1", "stages": []string{"RequestAdmit"}, "socket": admitSocket + "2"},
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
	stop := startAdmissionProcess(t, admitSocket, "1")
	startAdmissionProcess(t, admitSocket+"2", "2")
	observer := &testGovernancePlugin{mode: "observer", events: make(chan *pluginv1.Event, 64)}
	serveGovernancePlugin(t, observerSocket, observer)
	catalog := governanceCatalog(t, dir, admitSocket, observerSocket)

	process := startFullProcess(t, tempStore(t), func(opt *app.ServeOptions) {
		opt.DevelopmentPlugins = true
		opt.PluginCatalogFile = catalog
	})
	t.Cleanup(func() { process.stop(t) })
	barrier := mockopenai.NewBarrier()
	upstream := mockopenai.New(mockopenai.WithFinalFrameBarrier(barrier))
	var calls atomic.Int32
	var suffix atomic.Value
	suffix.Store("mock")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if extra := suffix.Load().(string); extra != "mock" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"model":"mock-a","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]%s}`, extra)
			return
		}
		upstream.Handler().ServeHTTP(w, r)
	}))
	defer server.Close()
	defer barrier.Release()
	client := &http.Client{Timeout: 30 * time.Second}
	second := mockopenai.New(mockopenai.WithUsage(mockopenai.Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3}))
	set := putFullDeclarations(t, client, process.admin, server.URL, startMock(t, second), "self_hosted")

	const ns = "/admin/v1/namespaces/default"
	admitRev := putDeclaration(t, client, process.admin+ns+"/plugins/admit/versions/v1", "", adminv1.PluginVersionSpec{
		Category: "l1", Carrier: "grpc", ImplementationID: "example/admit/1", Stages: []string{"RequestAdmit"},
	})
	obsRev := putDeclaration(t, client, process.admin+ns+"/plugins/obs/versions/v1", "", adminv1.PluginVersionSpec{
		Category: "observer", Carrier: "grpc", ImplementationID: "example/obs/1", Stages: []string{"ConsumeEvents"},
	})
	// Mount request admission on the route and observer on the entry.
	route := adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets:              []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}},
		RequestAdmitPipeline: []adminv1.PluginMount{{Active: "admit@v1"}},
	}
	routeURL := process.admin + ns + "/entries/chat/routes/mock-gpt"
	set.route = putDeclaration(t, client, routeURL, set.route, route)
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
			PrimaryAuth:     &adminv1.PluginMount{Active: "api-key@builtin", Config: json.RawMessage(fmt.Sprintf(`{"authDomain":"domain-a","keys":{%q:{"subject":"full-user","attrs":{"tier":"gold","private":"hidden-attr"}}}}`, fullAPIKey))},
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
	var committedV1 []adminv1.ResourceSelection
	reject := func(id, base string, selected []adminv1.ResourceSelection) {
		t.Helper()
		for _, path := range []string{"/admin/v1/releases/preview", "/admin/v1/releases"} {
			var body any = adminv1.PreviewRequest{ReleaseGroup: fullGroup, BaseRevision: base, Selections: selected}
			if path == "/admin/v1/releases" {
				body = adminv1.ReleaseRequest{RequestID: id, ReleaseGroup: fullGroup, BaseRevision: base, Selections: selected}
			}
			res := adminRequest(t, client, http.MethodPost, process.admin+path, "", body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusForbidden {
				t.Fatalf("%s %s status=%d, want forbidden", path, id, res.StatusCode)
			}
		}
		waitAdmitted(t, client, process.admin, base)
	}
	publish := func(id, base string) string {
		t.Helper()
		preview := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases/preview", "", adminv1.PreviewRequest{ReleaseGroup: fullGroup, BaseRevision: base, Selections: governanceSelections})
		var candidate adminv1.PreviewResponse
		previewErr := json.NewDecoder(preview.Body).Decode(&candidate)
		_ = preview.Body.Close()
		if previewErr != nil || preview.StatusCode != 200 || candidate.Plan.Revision == "" || candidate.Plan.Digest == "" {
			t.Fatalf("%s preview %d: %v", id, preview.StatusCode, previewErr)
		}
		baselineResponse := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "",
			adminv1.ReleaseRequest{
				RequestID: id, BaseRevision: base, ReleaseGroup: fullGroup,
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
		if baseline.CandidateRevision != candidate.Plan.Revision || baseline.PlanDigest != candidate.Plan.Digest {
			t.Fatalf("%s diverged from preview", id)
		}
		waitAdmitted(t, client, process.admin, baseline.CandidateRevision)
		if id == "baseline" {
			detail := adminRequest(t, client, http.MethodGet, process.admin+"/admin/v1/releases/"+baseline.ID, "", nil)
			var record adminv1.Release
			err := json.NewDecoder(detail.Body).Decode(&record)
			_ = detail.Body.Close()
			if err != nil || detail.StatusCode != 200 || record.CandidateRevision != baseline.CandidateRevision || len(record.Selections) != 5 {
				t.Fatalf("unexpected committed selection set: %v %+v", err, record)
			}
			committedV1 = record.Selections
		}

		return baseline.CandidateRevision
	}
	v1 := publish("baseline", "")
	send := func(want int) {
		t.Helper()
		resp := chat(t, client, process.dataURL)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("status %d want %d body %s err %v", resp.StatusCode, want, body, err)
		}
	}
	marker := admitSocket + ".reject"
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	send(429)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 || second.ChatRequests.Load() != 0 {
		t.Fatal("upstream called on rejection")
	}
	seen := map[string]bool{}
	terminal := func(want *pluginv1.Usage, attempts int) {
		t.Helper()
		var requestID string
		matched := map[string]bool{}
		timeout := time.After(3 * time.Second)
		for {
			select {
			case e := <-observer.events:
				for _, marker := range []string{"full-user", "domain-a", "hidden-attr", "gold", fullAPIKey} {
					if strings.Contains(e.String(), marker) {
						t.Fatal("observer received private admission data")
					}
				}
				if e.GetType() != "request.completed" && e.GetType() != "usage" {
					continue
				}
				if requestID == "" {
					requestID = e.GetRequestId()
				}
				if requestID == "" || requestID != e.GetRequestId() || matched[e.GetType()] || seen[e.GetRequestId()] || !proto.Equal(e.GetUsage(), want) {
					t.Fatalf("terminal %v want %v", e, want)
				}
				if e.GetType() == "request.completed" {
					var summary struct {
						Attempts int    `json:"attempts"`
						Result   string `json:"result"`
					}
					if err := json.Unmarshal(e.GetPayloadJson(), &summary); err != nil || summary.Attempts != attempts || summary.Result != "completed" {
						t.Fatalf("unexpected terminal summary: %s", e.GetPayloadJson())
					}
				}
				matched[e.GetType()] = true
				if len(matched) < 2 {
					continue
				}
				seen[requestID] = true
				return
			case <-timeout:
				t.Fatalf("missing terminal usage %v", want)
			}
		}
	}
	reported := func(a, b, c int64) *pluginv1.Usage {
		return &pluginv1.Usage{Availability: "reported", Semantics: "cumulative", InputTokens: &a, OutputTokens: &b, TotalTokens: &c}
	}
	full := reported(8, 16, 24)
	send(200)
	terminal(full, 1)
	for _, tc := range []struct {
		extra string
		want  *pluginv1.Usage
	}{
		{"", &pluginv1.Usage{Availability: "missing"}},
		{`,"usage":{"prompt_tokens":4}`, &pluginv1.Usage{Availability: "partial", Semantics: "cumulative", InputTokens: proto.Int64(4)}},
		{`,"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`, reported(0, 0, 0)},
	} {
		suffix.Store(tc.extra)
		send(200)
		terminal(tc.want, 1)
	}
	suffix.Store("mock")
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, process.dataURL+"/v1/chat/completions", bytes.NewBufferString(`{"model":"mock-gpt","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = fullHost
	req.Header.Set("Authorization", "Bearer "+fullAPIKey)
	req.Header.Set("Content-Type", "application/json")
	stream, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Body.Close() }()
	select {
	case <-barrier.Reached():
	case <-time.After(3 * time.Second):
		t.Fatalf("stream stalled status %d", stream.StatusCode)
	}
	original := governanceSelections[3]
	v2Rev := putDeclaration(t, client, process.admin+ns+"/plugins/admit/versions/v2", "", adminv1.PluginVersionSpec{Category: "l1", Carrier: "grpc", ImplementationID: "example/admit/2", Stages: []string{"RequestAdmit"}})
	route.RequestAdmitPipeline[0].Active = "admit@v2"
	// The first target refuses the connection before send. A safe failover
	// must retain the v2 request lease and settle only pool B's usage.
	var lc net.ListenConfig
	closed, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := "https://" + closed.Addr().String()
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	originalPool := governanceSelections[4]
	governanceSelections[4].Revision = putDeclaration(t, client, process.admin+ns+"/pools/pool-a", set.poolA, adminv1.BackendPoolSpec{
		Kind: "external", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamModel: "mock-a", UpstreamAuth: "none",
		Capabilities:    map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: []adminv1.Endpoint{{ID: "unreachable", Generation: "2", Address: address, Selectable: true}},
	})
	route.Targets = append(route.Targets, adminv1.RouteTarget{Pool: "pool-b", Weight: 0})
	route.L1Pipeline = adminv1.StagePipeline{Failover: []adminv1.PluginMount{{Active: "failover@builtin", Config: json.RawMessage(`{"order":["pool-a","pool-b"],"maxAttempts":2,"retryOn":["*"]}`)}}}
	governanceSelections[3].Revision = putDeclaration(t, client, routeURL, set.route, route)
	originalAdmit := governanceSelections[0]
	governanceSelections[0].Name = "admit@v2"
	governanceSelections[0].Revision = v2Rev
	// The v1 declaration is still live while its stream drains.
	reject("cropped-upgrade", v1, governanceSelections)
	governanceSelections = append(governanceSelections, originalAdmit)
	v2 := publish("upgrade", v1)
	send(200)
	terminal(reported(1, 2, 3), 2)
	read := func(socket string) string {
		data, err := os.ReadFile(socket + ".log")
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	count := strings.Count(read(admitSocket), "renew v1-6\n")
	awaitGovernance(t, func() bool { return strings.Count(read(admitSocket), "renew v1-6\n") > count })
	if strings.Contains(read(admitSocket), "release v1-6") {
		t.Fatal("old lease released early")
	}
	barrier.Release()
	body, err := io.ReadAll(stream.Body)
	if err != nil || stream.StatusCode != 200 || !bytes.Contains(body, []byte("[DONE]")) {
		t.Fatalf("stream %s %v", body, err)
	}
	terminal(full, 1)
	awaitGovernance(t, func() bool { return strings.Contains(read(admitSocket), "release v1-6\n") })
	governanceSelections[4] = originalPool
	governanceSelections[3] = original
	governanceSelections[0] = originalAdmit
	// The original input included unused pool-b. Only the exact committed
	// selection set is a rollback target, even for a fully authorized caller.
	reject("overselected-rollback", v2, governanceSelections[:len(governanceSelections)-1])
	governanceSelections = committedV1
	rollback := publish("rollback", v2)
	if rollback == v1 || rollback == v2 {
		t.Fatal("rollback reused revision")
	}
	send(200)
	terminal(full, 1)
	awaitGovernance(t, func() bool { return strings.Contains(read(admitSocket), "finish v1-7 completed\n") })
	old, newLog := read(admitSocket), read(admitSocket+"2")
	t.Logf("revisions %s -> %s -> %s, completed=%d, v1:\n%sv2:\n%s", v1, v2, rollback, len(seen), old, newLog)
	if strings.Count(old, "admit ") != 7 || strings.Count(old, "release ") != 6 || strings.Count(old, "release v1-6\n") != 1 || !strings.Contains(old, "release v1-7\n") || strings.Count(old, "finish ") != 6 || newLog != "admit v2-1\nrelease v2-1\nfinish v2-1 completed\n" || calls.Load() != 6 || second.ChatRequests.Load() != 1 {
		t.Fatalf("unexpected lifecycle, upstream=%d", calls.Load())
	}
	stop()
	send(503)
	if calls.Load() != 6 || second.ChatRequests.Load() != 1 {
		t.Fatal("upstream called on unavailable admission")
	}
}

func TestExternalTelemetryProjection(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}
	for _, host := range []bool{false, true} {
		for _, external := range []bool{false, true} {
			t.Run(fmt.Sprintf("host=%t/external=%t", host, external), func(t *testing.T) {
				dir := t.TempDir()
				socket := filepath.Join(dir, "obs.sock")
				observer := &testGovernancePlugin{mode: "observer", events: make(chan *pluginv1.Event, 8)}
				serveGovernancePlugin(t, socket, observer)
				catalog := governanceCatalog(t, dir, filepath.Join(dir, "unused"), socket)
				process := startFullProcess(t, tempStore(t), func(opt *app.ServeOptions) {
					opt.EnableTelemetry = host
					opt.DevelopmentPlugins = true
					opt.PluginCatalogFile = catalog
				})
				t.Cleanup(func() { process.stop(t) })
				client := &http.Client{Timeout: 5 * time.Second}
				mock := mockopenai.New(mockopenai.WithUsage(mockopenai.Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3}))
				set := putFullDeclarations(t, client, process.admin, startMock(t, mock), startMock(t, mockopenai.New()), "self_hosted")
				selected := selections(set)
				if external {
					ns := process.admin + "/admin/v1/namespaces/default"
					rev := putDeclaration(t, client, ns+"/plugins/obs/versions/v1", "", adminv1.PluginVersionSpec{Category: "observer", Carrier: "grpc", ImplementationID: "example/obs/1", Stages: []string{"ConsumeEvents"}})
					entry := struct {
						adminv1.EntrySpec
						AuthMode string `json:"authMode"`
					}{EntrySpec: adminv1.EntrySpec{
						ReleaseGroup: fullGroup, Listener: "data", Host: fullHost, PathPrefix: "/", MatchMode: "by_model",
						Protocol:        adminv1.PluginMount{Active: "openai-chat@builtin"},
						PrimaryAuth:     &adminv1.PluginMount{Active: "api-key@builtin", Config: json.RawMessage(fmt.Sprintf(`{"keys":{%q:"full-user"}}`, fullAPIKey))},
						ObserverPlugins: []adminv1.PluginMount{{Active: "obs@v1"}}}, AuthMode: "public"}
					set.entry = putDeclaration(t, client, ns+"/entries/chat", set.entry, entry)
					selected = append(selections(set), adminv1.ResourceSelection{Namespace: "default", Kind: "PluginVersion", Name: "obs@v1", Revision: rev})
				}
				release := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "", adminv1.ReleaseRequest{RequestID: "projection", ReleaseGroup: fullGroup, Selections: selected})
				defer release.Body.Close()
				var published adminv1.Release
				if err := json.NewDecoder(release.Body).Decode(&published); err != nil || release.StatusCode != 202 {
					t.Fatalf("release: %d %v", release.StatusCode, err)
				}
				waitAdmitted(t, client, process.admin, published.CandidateRevision)
				response := chat(t, client, process.dataURL)
				defer response.Body.Close()
				if response.StatusCode != 200 || mock.ChatRequests.Load() != 1 {
					t.Fatalf("status=%d calls=%d", response.StatusCode, mock.ChatRequests.Load())
				}
				if external {
					awaitGovernance(t, func() bool { return len(observer.events) >= 2 })
					for range 2 {
						event := <-observer.events
						if strings.Contains(event.String(), "full-user") || strings.Contains(event.String(), fullAPIKey) || event.GetUsage().GetTotalTokens() != 3 {
							t.Fatalf("invalid external event: %v", event)
						}
					}
				}
				awaitGovernance(t, func() bool {
					res := adminRequest(t, client, http.MethodGet, process.admin+"/admin/v1/telemetry/caller-keys/stats?releaseGroup="+fullGroup+"&window=7d", "", nil)
					defer res.Body.Close()
					if !host {
						return res.StatusCode == 503
					}
					var stats adminv1.TelemetryCallerKeyStats
					if err := json.NewDecoder(res.Body).Decode(&stats); err != nil || res.StatusCode != 200 {
						t.Fatalf("stats: %d %v", res.StatusCode, err)
					}
					return len(stats.Items) == 1 && stats.Items[0].Subject == "full-user" && stats.Items[0].Requests == 1 && stats.Items[0].TotalTokens == 3
				})
				process.stop(t)
				if len(observer.events) != 0 {
					t.Fatal("unexpected external deliveries")
				}
			})
		}
	}
}
