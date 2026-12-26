package integration_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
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
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

const (
	scorerName           = "fixture-score"
	scorerVersion        = "v1"
	scorerImplementation = "example/fixture-score/1"
)

func TestSplitExternalPluginRevocationThroughGateway(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}

	catalog, scorer := startSplitScorer(t)
	runSplitRevocation(t, catalog, "", func() int { return int(scorer.calls.Load()) })
}
func runSplitRevocation(t *testing.T, catalog, trust string, calls func() int) {
	dir := t.TempDir()
	certificates := testutil.NewTestCertificates(t)
	dsn := "sqlite://" + filepath.Join(dir, "shared.db")
	cp, adminURL, controlURL := startControlProcess(t, app.ServeOptions{
		Mode: "cp", StoreDSN: dsn, ReleaseGroup: integrationGroup,
		TLSCertFile: certificates.ServerCertPath, TLSKeyFile: certificates.ServerKeyPath, TLSCAFile: certificates.CAPath,
		WrappingKeyFile:   writeFixture(t, dir, "wrapping.key", []byte("fixture-key-00000000000000000000")),
		AdminTokenFile:    writeFixture(t, dir, "admin.token", []byte(adminToken)),
		PluginCatalogFile: catalog, DevelopmentPlugins: trust == "", Production: trust != "", PluginTrustFile: trust,
	}, "control")
	probe := mtlsClient(certificates.ClientTLSConfigWithURIs(t, peerURI+"probe"))
	waitProcessStatus(t, probe, adminURL+"/readyz", cp, http.StatusOK)
	admin := mtlsClient(certificates.ClientTLSConfigWithURIs(t, peerURI+"admin"))
	options := dataPlaneOptions(t, "dp-plugin", integrationGroup, controlURL, certificates)
	options.Production = trust != ""
	options.DevelopmentPlugins = trust == ""
	options.PluginTrustFile = trust
	options.PluginCatalogFile = catalog
	const streamBudget = 30 * time.Second
	options.WriteTimeout = streamBudget
	options.RequestTimeout = streamBudget
	dp, dataURL := startDataProcess(t, options)
	data := &http.Client{Timeout: streamBudget}
	waitProcessStatus(t, data, dataURL+"/readyz", dp, http.StatusServiceUnavailable)

	final := mockopenai.NewBarrier()
	affected := mockopenai.New(mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "before revocation"}),
		mockopenai.WithFinalFrameBarrier(final))
	affectedURL := startMock(t, affected)
	t.Cleanup(final.Release)
	unaffected := mockopenai.New()
	unaffectedURL := startMock(t, unaffected)
	publishSplitScorerPlan(t, admin, adminURL, affectedURL, unaffectedURL)
	waitProcessStatus(t, data, dataURL+"/readyz", dp, http.StatusOK)

	evidence := sessionEvidenceReader(t, dsn)
	member := evidence().Members["dp-plugin"]
	if !member.admitted(member.AppliedRevision) || member.AppliedRevision == "" {
		t.Fatal("missing initial admission")
	}
	started := time.Now()
	response := splitRevocationChat(t, data, dataURL, "mock-gpt", true)
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("initial stream status = %s", response.Status)
	}
	scanner := bufio.NewScanner(response.Body)
	found := false
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), "before revocation") {
			found = true
			break
		}
	}
	if err := scanner.Err(); err != nil || !found || calls() != 1 {
		t.Fatalf("did not observe scorer and first stream frame: calls=%d err=%v", calls(), err)
	}

	revoke := adminRequest(t, admin, http.MethodPost, adminURL+"/admin/v1/revocations", "", adminv1.RevocationRequest{
		RequestID: "revoke-external", ReleaseGroup: integrationGroup, Kind: "plugin",
		VersionID: "default/" + scorerName + "@" + scorerVersion, CancelInFlight: true,
	})
	defer revoke.Body.Close()
	var receipt adminv1.Revocation
	if revoke.StatusCode != http.StatusAccepted || json.NewDecoder(revoke.Body).Decode(&receipt) != nil || receipt.Watermark == "" || receipt.Watermark == "0" {
		t.Fatalf("missing accepted revocation watermark, HTTP %d", revoke.StatusCode)
	}
	select {
	case observed := <-affected.Cancellations():
		if !observed.Cancelled || time.Since(started) >= streamBudget/2 {
			t.Fatal("upstream did not observe cancellation independently of the stream deadline")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("split gateway did not cancel the active upstream stream")
	}

	t.Logf("upstream cancellation after %s", time.Since(started))
	blocked := splitRevocationChat(t, data, dataURL, "mock-gpt", false)
	defer blocked.Body.Close()
	expectSplitRevocationStatus(t, blocked, http.StatusServiceUnavailable)
	if affected.ChatRequests.Load() != 1 || calls() != 1 {
		t.Fatalf("revoked inference reached a dependency: model calls=%d, scorer calls=%d",
			affected.ChatRequests.Load(), calls())
	}
	// An ordinary push cancels the stream before an authoritative refresh
	// at the new watermark can renew ingress. Group convergence requires
	// current CP refresh evidence, then DP readiness confirms local admission.
	type groupStatus struct {
		Converged           bool
		CommittedRevision   string
		RevocationWatermark uint64
	}
	waitAdminJSON(t, admin, adminURL+"/admin/v1/release-groups/"+integrationGroup+"/status", "group refreshed at revoked watermark", func(s groupStatus) bool {
		return s.Converged && s.CommittedRevision == member.AppliedRevision && fmt.Sprint(s.RevocationWatermark) == receipt.Watermark
	})
	waitProcessStatus(t, data, dataURL+"/readyz", dp, http.StatusOK)
	if evidence().Members["dp-plugin"] != member {
		t.Fatal("session or admission changed during refresh")
	}
	t.Logf("revocation watermark=%s, same session ready after %s", receipt.Watermark, time.Since(started))
	// Bound the pair of one-shot requests inside the fresh admission window.
	window := time.Now()
	checkClient := &http.Client{Timeout: time.Second}
	again := splitRevocationChat(t, checkClient, dataURL, "mock-gpt", false)
	defer again.Body.Close()
	var rejection struct{ Error, Reason string }
	if again.StatusCode != http.StatusServiceUnavailable || json.NewDecoder(again.Body).Decode(&rejection) != nil || rejection.Error != http.StatusText(http.StatusServiceUnavailable) || rejection.Reason != "" {
		t.Fatalf("post-refresh rejection HTTP %d error=%q reason=%q", again.StatusCode, rejection.Error, rejection.Reason)
	}
	if affected.ChatRequests.Load() != 1 || calls() != 1 || unaffected.ChatRequests.Load() != 0 {
		t.Fatal("post-refresh rejection reached a dependency")
	}
	unrelated := splitRevocationChat(t, checkClient, dataURL, "unaffected", false)
	defer unrelated.Body.Close()
	expectSplitRevocationStatus(t, unrelated, http.StatusOK)
	if time.Since(window) >= 2*time.Second || unaffected.ChatRequests.Load() != 1 || affected.ChatRequests.Load() != 1 || calls() != 1 || evidence().Members["dp-plugin"] != member {
		t.Fatal("unexpected dependency counts or changed session during unrelated request")
	}
}

func publishSplitScorerPlan(t *testing.T, client *http.Client, adminURL, affected, unaffected string) {
	t.Helper()
	const ns = "/admin/v1/namespaces/default"
	refs := putDeclarations(t, client, adminURL, affected)
	pluginKey := scorerName + "@" + scorerVersion
	pluginRevision := putDeclaration(t, client, adminURL+ns+"/plugins/"+scorerName+"/versions/"+scorerVersion, "", adminv1.PluginVersionSpec{
		Category: "l2", Carrier: "grpc", ImplementationID: scorerImplementation, Stages: []string{"Score"},
	})
	pool := poolDeclaration(affected, upstreamModelA)
	pool.L2Pipeline.Score = []adminv1.PluginMount{{Active: pluginKey}}
	refs.Pool = putDeclaration(t, client, adminURL+ns+"/pools/pool-a", refs.Pool, pool)
	poolRevision := putDeclaration(t, client, adminURL+ns+"/pools/pool-b", "", poolDeclaration(unaffected, upstreamModelB))
	routeRevision := putDeclaration(t, client, adminURL+ns+"/entries/chat/routes/unaffected", "", adminv1.ModelRouteSpec{
		Model: "unaffected", OperationID: "openai.chat", Targets: []adminv1.RouteTarget{{Pool: "pool-b", Weight: 100}},
	})
	publish(t, client, adminURL, "external-release", "", refs,
		adminv1.ResourceSelection{Namespace: "default", Kind: "PluginVersion", Name: pluginKey, Revision: pluginRevision},
		adminv1.ResourceSelection{Namespace: "default", Kind: "BackendPool", Name: "pool-b", Revision: poolRevision},
		adminv1.ResourceSelection{Namespace: "default", Kind: "ModelRoute", Name: "unaffected", Revision: routeRevision},
	)
}

func splitRevocationChat(t *testing.T, client *http.Client, dataURL, model string, stream bool) *http.Response {
	t.Helper()
	payload := fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"hello"}]}`, model, stream)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		dataURL+"/v1/chat/completions", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "chat.example.test"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+callerToken)
	response, err := client.Do(request) //nolint:gosec // Target is a test-owned loopback URL.
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func expectSplitRevocationStatus(t *testing.T, response *http.Response, want int) {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != want {
		t.Fatalf("HTTP %d, want %d: body=%s err=%v", response.StatusCode, want, body, err)
	}
}

type splitScorer struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL2Server
	calls atomic.Int32
}

func (*splitScorer) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{
		Name: scorerName, Version: scorerVersion, ImplementationId: scorerImplementation, Category: "l2",
		Runtime: "grpc", Stages: []string{"Score"}, ContractVersion: "inferbraid.plugin.v1",
	}, nil
}

func (*splitScorer) ValidateConfig(context.Context, *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (s *splitScorer) Score(_ context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.ScoreResponse, error) {
	s.calls.Add(1)
	if len(req.GetCandidates()) != 1 || req.GetCall().GetMode() != "live" {
		return nil, status.Error(codes.InvalidArgument, "unexpected score inputs")
	}
	return &pluginv1.ScoreResponse{Scores: []*pluginv1.CandidateScore{
		{CandidateId: req.GetCandidates()[0].GetId(), Score: 1},
	}}, nil
}

func startSplitScorer(t *testing.T) (string, *splitScorer) {
	t.Helper()
	dir := t.TempDir()
	socket := filepath.Join(dir, "score.sock")
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	scorer := &splitScorer{}
	pluginv1.RegisterPluginInfoServer(server, scorer)
	pluginv1.RegisterL2Server(server, scorer)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	catalog := fmt.Sprintf(`[{"name":%q,"version":%q,"implementationId":%q,"category":"l2","stages":["Score"],"socket":%q}]`,
		scorerName, scorerVersion, scorerImplementation, socket)
	return writeFixture(t, dir, "plugins.json", []byte(catalog)), scorer
}
