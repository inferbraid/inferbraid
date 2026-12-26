package full_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	controlrelease "github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

type testScorer struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL2Server
	override      atomic.Pointer[pluginv1.ScoreResponse]
	wrongIdentity atomic.Bool
	requiresHost  atomic.Bool
	filterCalls   atomic.Int32
	calls         atomic.Int32
}

type testPoolPolicy struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL1Server
	matches atomic.Int32
	filters atomic.Int32
}

func (*testPoolPolicy) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{
		Name: "demo-pools", Version: "v1", ImplementationId: "example/pool-policy/1",
		Category: "l1", Runtime: "grpc", Stages: []string{"Match", "Filter"}, ContractVersion: "inferbraid.plugin.v1",
	}, nil
}

func (*testPoolPolicy) ValidateConfig(_ context.Context, req *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: testEndpointConfig(req.GetConfig()) != ""}, nil
}

func (s *testPoolPolicy) Match(_ context.Context, req *pluginv1.L1DecisionRequest) (*pluginv1.MatchResponse, error) {
	s.matches.Add(1)
	if req.GetSubject() != nil || len(req.GetAttrs()) != 0 || req.GetMeta().GetOperationId() != "openai.chat" ||
		req.GetCall().GetMode() != "live" {
		return nil, status.Error(codes.InvalidArgument, "unexpected Match input")
	}
	return &pluginv1.MatchResponse{PreferredIds: []string{testEndpointConfig(req.GetConfig())}}, nil
}

func (s *testPoolPolicy) Filter(_ context.Context, req *pluginv1.L1DecisionRequest) (*pluginv1.FilterResponse, error) {
	s.filters.Add(1)
	candidates := req.GetCandidates()
	if len(candidates) != 2 || candidates[0].GetId() != "pool-b" {
		return nil, status.Error(codes.InvalidArgument, "expected Match preference ordering")
	}
	return &pluginv1.FilterResponse{CandidateIds: []string{testEndpointConfig(req.GetConfig())}}, nil
}

func (s *testScorer) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	id := "example/scorer/1"
	if s.wrongIdentity.Load() {
		id = "example/scorer/unexpected"
	}
	desc := &pluginv1.DescribeResponse{
		Name: "demo-score", Version: "v1", ImplementationId: id,
		Category: "l2", Runtime: "grpc", Stages: []string{"Filter", "Score"},
		ContractVersion: "inferbraid.plugin.v1",
	}
	if s.requiresHost.Load() {
		// This is supported by Core's wire plans, but is not a scorer privilege.
		desc.RequiredCapabilities = []string{"chat.v1"}
	}
	return desc, nil
}

func (*testScorer) ValidateConfig(_ context.Context, req *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: testEndpointConfig(req.GetConfig()) != ""}, nil
}

func testEndpointConfig(raw []byte) string {
	var cfg struct {
		Endpoint string `json:"endpoint"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return ""
	}
	return cfg.Endpoint
}

func (s *testScorer) Filter(_ context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.FilterResponse, error) {
	s.filterCalls.Add(1)
	var ids []string
	drop := testEndpointConfig(req.GetConfig())
	if drop == "" {
		return nil, status.Error(codes.InvalidArgument, "missing filter config")
	}
	for _, candidate := range req.GetCandidates() {
		if candidate.GetId() != drop {
			ids = append(ids, candidate.GetId())
		}
	}
	return &pluginv1.FilterResponse{CandidateIds: ids}, nil
}

func (s *testScorer) Score(_ context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.ScoreResponse, error) {
	s.calls.Add(1)
	call := req.GetCall()
	target := testEndpointConfig(req.GetConfig())
	if target == "" || call.GetMode() != "live" || call.GetRequestId() == "" || call.GetConfigVersionId() == "" ||
		len(req.GetCandidates()) != 2 {
		return nil, status.Error(codes.InvalidArgument, "missing live call metadata or score config")
	}
	if out := s.override.Load(); out != nil {
		return out, nil
	}
	return &pluginv1.ScoreResponse{Scores: []*pluginv1.CandidateScore{{CandidateId: target, Score: 1}}}, nil
}

func serveProtoPlugin(t testing.TB, socket string, register func(*grpc.Server)) {
	t.Helper()
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	register(server)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
}

func TestExternalProtobufScorerThroughAdminRelease(t *testing.T) {
	runScorerMigration(t, nil)
}

// Only the test harness may read the fixture ledger. Public group status
// intentionally cannot supply the generation used for withdrawal.
func fixtureLedger(t *testing.T, path string) []byte {
	t.Helper()
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var raw []byte
	if err := db.QueryRowContext(t.Context(), `SELECT payload FROM objects WHERE namespace='_system' AND kind='release_group_state' AND name=?`, fullGroup).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}
func migrationAdmission(t *testing.T, path string, active adminv1.Release, state controlrelease.MemberState) string {
	t.Helper()
	raw := fixtureLedger(t, path)
	var ledger struct {
		ReleaseGroup, DesiredRevision, DesiredPlanDigest string
		Members                                          map[string]controlrelease.MemberRecord
	}
	if err := json.Unmarshal(raw, &ledger); err != nil {
		t.Fatal(err)
	}
	m := ledger.Members["merged-dp"]
	if ledger.ReleaseGroup != fullGroup || ledger.DesiredRevision != active.CandidateRevision || ledger.DesiredPlanDigest != active.PlanDigest ||
		m.InstanceID != "merged-dp" || m.State != state || m.AdmissionGeneration == "" || m.AdmissionRevision != active.CandidateRevision ||
		m.AppliedRevision != active.CandidateRevision || m.AppliedPlanDigest != active.PlanDigest {
		t.Fatalf("fixture ledger does not confirm %s admission on the active release", state)
	}
	return m.AdmissionGeneration
}

func runScorerMigration(t *testing.T, upgrade func(*app.ServeOptions)) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}

	dir := t.TempDir()
	socket, l1Socket := filepath.Join(dir, "score.sock"), filepath.Join(dir, "pools.sock")
	scorer, poolPolicy := &testScorer{}, &testPoolPolicy{}
	serveProtoPlugin(t, socket, func(server *grpc.Server) {
		pluginv1.RegisterPluginInfoServer(server, scorer)
		pluginv1.RegisterL2Server(server, scorer)
	})
	serveProtoPlugin(t, l1Socket, func(server *grpc.Server) {
		pluginv1.RegisterPluginInfoServer(server, poolPolicy)
		pluginv1.RegisterL1Server(server, poolPolicy)
	})
	catalogFile := filepath.Join(dir, "plugins.json")
	raw, err := developmentCatalog([]map[string]any{{
		"name": "demo-score", "version": "v1", "implementationId": "example/scorer/1",
		"category": "l2", "stages": []string{"Filter", "Score"}, "socket": socket,
	}, {
		"name": "demo-pools", "version": "v1", "implementationId": "example/pool-policy/1",
		"category": "l1", "stages": []string{"Match", "Filter"}, "socket": l1Socket,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalogFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	storePath := tempStore(t)
	process := startFullProcess(t, storePath, func(opt *app.ServeOptions) {
		opt.DevelopmentPlugins = true
		opt.PluginCatalogFile = catalogFile
	})
	t.Cleanup(func() { process.stop(t) })
	first, preferred := mockopenai.New(), mockopenai.New()
	firstURL, preferredURL := startMock(t, first), startMock(t, preferred)
	client := &http.Client{Timeout: 5 * time.Second}
	set := putFullDeclarations(t, client, process.admin, firstURL, preferredURL, "self_hosted")
	builtinSet := set
	baseline := publishPlan(t, client, process.admin, "grpc-score-baseline", "", set)
	waitAdmitted(t, client, process.admin, baseline.CandidateRevision)

	catalog := adminRequest(t, client, http.MethodGet, process.admin+"/admin/v1/plugins", "", nil)
	var installed struct {
		Plugins []struct {
			Key              string `json:"key"`
			ImplementationID string `json:"implementationId"`
			Publishable      bool   `json:"publishable"`
		} `json:"plugins"`
	}
	err = json.NewDecoder(catalog.Body).Decode(&installed)
	_ = catalog.Body.Close()
	if err != nil || catalog.StatusCode != http.StatusOK {
		t.Fatalf("read catalog: %s (%v)", catalog.Status, err)
	}
	found := false
	for _, plugin := range installed.Plugins {
		found = found || (plugin.Key == "demo-score@v1" && plugin.ImplementationID == "example/scorer/1" && plugin.Publishable)
	}
	if !found {
		t.Fatalf("trusted registration missing from public catalog")
	}

	const ns = "/admin/v1/namespaces/default"
	pluginURL := process.admin + ns + "/plugins/demo-score/versions/v1"
	rev := putDeclaration(t, client, pluginURL, "", adminv1.PluginVersionSpec{
		Category: "l2", Carrier: "grpc", ImplementationID: "unregistered-implementation",
		Stages: []string{"Filter", "Score"}, Labels: map[string]string{"publishable": "true"},
	})
	l1Rev := putDeclaration(t, client, process.admin+ns+"/plugins/demo-pools/versions/v1", "", adminv1.PluginVersionSpec{
		Category: "l1", Carrier: "grpc", ImplementationID: "example/pool-policy/1", Stages: []string{"Match", "Filter"},
	})
	set.route = putDeclaration(t, client, process.admin+ns+"/entries/chat/routes/mock-gpt", set.route, adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 1}, {Pool: "pool-b", Weight: 100}},
		L1Pipeline: adminv1.StagePipeline{
			Match:  []adminv1.PluginMount{{Active: "demo-pools@v1", Config: json.RawMessage(`{"endpoint":"pool-b"}`)}},
			Filter: []adminv1.PluginMount{{Active: "demo-pools@v1", Config: json.RawMessage(`{"endpoint":"pool-a"}`)}},
		},
	})
	set.poolA = putDeclaration(t, client, process.admin+ns+"/pools/pool-a", set.poolA, adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}, UpstreamAuth: "none",
		Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: []adminv1.Endpoint{
			{ID: "first", Generation: "1", Address: firstURL, Selectable: true},
			{ID: "preferred", Generation: "1", Address: preferredURL, Selectable: true},
			{ID: "excluded", Generation: "1", Address: firstURL, Selectable: true},
		},
		L2Pipeline: adminv1.StagePipeline{
			Filter: []adminv1.PluginMount{{Active: "demo-score@v1", Config: json.RawMessage(`{"endpoint":"excluded"}`)}},
			Score:  []adminv1.PluginMount{{Active: "demo-score@v1", Config: json.RawMessage(`{"endpoint":"preferred","weight":1}`)}},
		},
	})
	selected := func() []adminv1.ResourceSelection {
		return append(selections(set),
			adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: "demo-score@v1", Revision: rev},
			adminv1.ResourceSelection{Kind: "PluginVersion", Namespace: "default", Name: "demo-pools@v1", Revision: l1Rev})
	}
	preview := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases/preview", "", adminv1.PreviewRequest{
		ReleaseGroup: fullGroup, BaseRevision: baseline.CandidateRevision, Selections: selected(),
	})
	var invalid adminv1.APIError
	err = json.NewDecoder(preview.Body).Decode(&invalid)
	_ = preview.Body.Close()
	if err != nil || preview.StatusCode != http.StatusUnprocessableEntity ||
		len(invalid.Issues) == 0 || invalid.Issues[0].Code != "unpublishable_capability" {
		t.Fatalf("preview must reject a declaration that does not match the catalog: %s %+v (%v)",
			preview.Status, invalid, err)
	}
	rev = putDeclaration(t, client, pluginURL, rev, adminv1.PluginVersionSpec{
		Category: "l2", Carrier: "grpc", ImplementationID: "example/scorer/1", Stages: []string{"Filter", "Score"},
		RequiredCapabilities: []string{"chat.v1@1"},
	})
	assertReleaseIssue(t, client, process.admin, adminv1.ReleaseRequest{
		RequestID: "grpc-score-privilege", ReleaseGroup: fullGroup,
		BaseRevision: baseline.CandidateRevision, Selections: selected(),
	}, "", "unsupported_capability")
	rev = putDeclaration(t, client, pluginURL, rev, adminv1.PluginVersionSpec{
		Category: "l2", Carrier: "grpc", ImplementationID: "example/scorer/1", Stages: []string{"Filter", "Score"},
	})

	submit := func(id, base string) adminv1.Release {
		t.Helper()
		result := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "", adminv1.ReleaseRequest{
			RequestID: id, ReleaseGroup: fullGroup, BaseRevision: base,
			Selections: selected(),
		})
		defer result.Body.Close()
		if result.StatusCode != http.StatusAccepted {
			body, _ := io.ReadAll(result.Body)
			t.Fatalf("submit external scorer: %s %s", result.Status, body)
		}
		var release adminv1.Release
		if err := json.NewDecoder(result.Body).Decode(&release); err != nil {
			t.Fatal(err)
		}
		return release
	}

	for _, tt := range []struct {
		requestID string
		fault     *atomic.Bool
	}{
		{"grpc-score-mismatch", &scorer.wrongIdentity},
		{"grpc-score-unsupported-host", &scorer.requiresHost},
	} {
		tt.fault.Store(true)
		failed := submit(tt.requestID, baseline.CandidateRevision)
		deadline := time.Now().Add(5 * time.Second)
		for failed.State != "Failed" {
			if time.Now().After(deadline) {
				t.Fatalf("release %q did not fail: %+v", tt.requestID, failed)
			}
			response := adminRequest(t, client, http.MethodGet, process.admin+"/admin/v1/releases/"+failed.ID, "", nil)
			err := json.NewDecoder(response.Body).Decode(&failed)
			_ = response.Body.Close()
			if err != nil || response.StatusCode != http.StatusOK {
				t.Fatalf("read candidate: %s, %v", response.Status, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		tt.fault.Store(false)
	}
	response := chat(t, client, process.dataURL)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || first.ChatRequests.Load() != 1 ||
		preferred.ChatRequests.Load() != 0 || scorer.calls.Load() != 0 {
		t.Fatalf("failed warmup replaced the baseline: status=%s first=%d plugin=%d",
			response.Status, first.ChatRequests.Load(), scorer.calls.Load())
	}
	active := submit("grpc-score-active", baseline.CandidateRevision)
	waitAdmitted(t, client, process.admin, active.CandidateRevision)
	response = chat(t, client, process.dataURL)
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || first.ChatRequests.Load() != 1 ||
		preferred.ChatRequests.Load() != 1 || scorer.calls.Load() != 1 || scorer.filterCalls.Load() != 1 ||
		poolPolicy.matches.Load() != 1 || poolPolicy.filters.Load() != 1 {
		t.Fatalf("external pipeline did not choose the preferred endpoint: %s %s (upstreams %d/%d; stages %d/%d/%d/%d)",
			response.Status, body, first.ChatRequests.Load(), preferred.ChatRequests.Load(),
			poolPolicy.matches.Load(), poolPolicy.filters.Load(), scorer.filterCalls.Load(), scorer.calls.Load())
	}
	scorer.override.Store(&pluginv1.ScoreResponse{Scores: []*pluginv1.CandidateScore{{CandidateId: "unknown-endpoint", Score: 1}}})
	response = chat(t, client, process.dataURL)
	_ = response.Body.Close()
	if response.StatusCode == http.StatusOK || first.ChatRequests.Load() != 1 ||
		preferred.ChatRequests.Load() != 1 || scorer.calls.Load() != 2 {
		t.Fatalf("out-of-set score must be rejected before inference: %s", response.Status)
	}
	priorAdmission := migrationAdmission(t, storePath, active, controlrelease.MemberReady)
	// Upgrade without the unsigned catalog. The old external plan cannot restore.
	process.stop(t)
	process = startFullProcess(t, storePath, func(opt *app.ServeOptions) {
		if upgrade != nil {
			upgrade(opt)
		}
	})
	if upgrade != nil {
		res := adminRequest(t, client, http.MethodGet, process.dataURL+"/statusz", "", nil)
		var recovery struct {
			Error, CommittedRevision string
			Ready, Admitted          bool
		}
		err = json.NewDecoder(res.Body).Decode(&recovery)
		_ = res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK || recovery.Error != "runtime unavailable" || recovery.Ready || recovery.Admitted || recovery.CommittedRevision != active.CandidateRevision {
			t.Fatalf("expected a redacted unavailable runtime on the pinned release: status=%d err=%v", res.StatusCode, err)
		}
	}
	for _, endpoint := range []string{process.dataURL + "/readyz", process.admin + "/readyz"} {
		res := adminRequest(t, client, http.MethodGet, endpoint, "", nil)
		_ = res.Body.Close()
		want := http.StatusServiceUnavailable
		if endpoint == process.admin+"/readyz" {
			want = http.StatusOK
		}
		if res.StatusCode != want {
			t.Fatalf("%s returned %s", endpoint, res.Status)
		}
	}
	response = chat(t, client, process.dataURL)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable || first.ChatRequests.Load() != 1 || preferred.ChatRequests.Load() != 1 || scorer.calls.Load() != 2 {
		t.Fatalf("untrusted plan reached inference: %s", response.Status)
	}
	// The harness observed stop returning. Match the old admission again after
	// failed recovery before confirming termination of that exact generation.
	if migrationAdmission(t, storePath, active, controlrelease.MemberUnknown) != priorAdmission {
		t.Fatal("failed restart changed the admission generation")
	}
	blocked := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "", adminv1.ReleaseRequest{RequestID: "premature", ReleaseGroup: fullGroup, BaseRevision: active.CandidateRevision, Selections: selections(builtinSet)})
	_ = blocked.Body.Close()
	if blocked.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("lost admission bypassed isolation gate: %s", blocked.Status)
	}
	path := process.admin + "/admin/v1/withdrawals"
	withdraw := adminRequest(t, client, http.MethodPost, path, "", adminv1.WithdrawalRequest{RequestID: "old-process", ReleaseGroup: fullGroup, InstanceID: "merged-dp", AdmissionGeneration: priorAdmission, CoverageVersion: "1", IngressCoverage: []string{"fixture"}})
	_ = withdraw.Body.Close()
	if withdraw.StatusCode != http.StatusAccepted {
		t.Fatal(withdraw.Status)
	}
	confirmation := adminRequest(t, client, http.MethodPut, path+"/old-process/termination-confirmation", "", adminv1.Confirmation{RequestID: "stopped", Evidence: "fixture server exit observed"})
	_ = confirmation.Body.Close()
	if confirmation.StatusCode != http.StatusOK {
		t.Fatal(confirmation.Status)
	}
	repaired := publishPlan(t, client, process.admin, "repair", active.CandidateRevision, builtinSet)
	waitAdmitted(t, client, process.admin, repaired.CandidateRevision)
	response = chat(t, client, process.dataURL)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || first.ChatRequests.Load() != 2 || preferred.ChatRequests.Load() != 1 || scorer.calls.Load() != 2 {
		t.Fatalf("repair did not restore built-in routing: %s", response.Status)
	}
	// Roll back the catalog only after the transition revision is admitted.
	process.stop(t)
	process = startFullProcess(t, storePath)
	waitAdmitted(t, client, process.admin, repaired.CandidateRevision)
	response = chat(t, client, process.dataURL)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || first.ChatRequests.Load() != 3 || preferred.ChatRequests.Load() != 1 || scorer.calls.Load() != 2 {
		t.Fatalf("transition plan did not survive catalog rollback: %s", response.Status)
	}
}
