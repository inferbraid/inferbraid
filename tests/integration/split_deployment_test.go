package integration_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // PostgreSQL driver for test schema isolation.

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

const (
	helperEnvironment  = "INFERBRAID_INTEGRATION_HELPER"
	optionsEnvironment = "INFERBRAID_INTEGRATION_OPTIONS"
	integrationGroup   = "integration"
	adminToken         = "test-token"
	postgresDSNEnv     = "INFERBRAID_TEST_POSTGRES_DSN"
)

func TestInferBraidProcess(t *testing.T) {
	if os.Getenv(helperEnvironment) != "1" {
		return
	}
	var options app.ServeOptions
	if err := json.Unmarshal([]byte(os.Getenv(optionsEnvironment)), &options); err != nil {
		t.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Serve(ctx, options); err != nil {
		t.Fatal(err)
	}
}

func TestSplitDeploymentMTLSFailoverAndGateSQLite(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "shared.db")
	runSplitDeploymentMTLSFailoverAndGate(t, "sqlite://"+storePath, "sqlite")
}

func TestSplitDeploymentMTLSFailoverAndGatePostgres(t *testing.T) {
	base := os.Getenv(postgresDSNEnv)
	if base == "" {
		t.Skipf("SKIP postgres split integration: %s is not set", postgresDSNEnv)
	}
	runSplitDeploymentMTLSFailoverAndGate(t, isolatedPostgresDSN(t, base), "postgres")
}

// isolatedPostgresDSN gives each run its own schema so the shared CI database
// cannot mask cross-run state. The DSN is verified by the process-reported
// Store driver in runSplitDeploymentMTLSFailoverAndGate.
func isolatedPostgresDSN(t *testing.T, base string) string {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run in reverse order, so the schema is dropped before closing db.
	t.Cleanup(func() { _ = db.Close() })
	schema := fmt.Sprintf("inferbraid_it_%d", time.Now().UnixNano())
	if _, err := db.ExecContext(ctx, fmt.Sprintf("CREATE SCHEMA %q", schema)); err != nil {
		t.Fatalf("create isolated schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(ctx, fmt.Sprintf("DROP SCHEMA %q CASCADE", schema)); err != nil {
			t.Errorf("drop isolated schema: %v", err)
		}
	})

	if parsed, err := url.Parse(base); err == nil && parsed.Scheme == "postgres" {
		query := parsed.Query()
		query.Set("search_path", schema)
		parsed.RawQuery = query.Encode()
		return parsed.String()
	}
	return strings.TrimRight(base, " ") + " search_path=" + schema
}

func runSplitDeploymentMTLSFailoverAndGate(
	t *testing.T, storeDSN, wantStore string,
) {
	t.Helper()
	certificates := testutil.NewTestCertificates(t)
	wrappingKeyPath := filepath.Join(t.TempDir(), "wrapping.key")
	if err := os.WriteFile(wrappingKeyPath, bytes.Repeat([]byte{0x42}, 32), 0o600); err != nil {
		t.Fatal(err)
	}

	mock := mockopenai.New(mockopenai.WithInstanceID("split-mock"))
	mockURL := startMock(t, mock)

	cp1Admin, cp1Control := reserveAddress(t), reserveAddress(t)
	cp2Admin, cp2Control := reserveAddress(t), reserveAddress(t)
	dp1Data, dp2Data, crossData := reserveAddress(t), reserveAddress(t), reserveAddress(t)
	cp1 := startProcess(t, app.ServeOptions{
		Mode: "cp", ServiceID: "cp-1",
		StoreDSN:    storeDSN,
		AdminListen: cp1Admin, ControlListen: cp1Control,
		ReleaseGroup:    integrationGroup,
		TLSCertFile:     certificates.ServerCertPath,
		TLSKeyFile:      certificates.ServerKeyPath,
		TLSCAFile:       certificates.CAPath,
		WrappingKeyFile: wrappingKeyPath,
		ReadTimeout:     5 * time.Second, WriteTimeout: 5 * time.Second,
	})
	adminClient := mtlsClient(certificates.ClientTLSConfig())
	cp1AdminURL := "https://" + cp1Admin
	cp2AdminURL := "https://" + cp2Admin
	waitProcessStatus(t, adminClient, cp1AdminURL+"/healthz", cp1)
	assertStoreDriver(t, adminClient, cp1AdminURL, wantStore)
	cp2 := startProcess(t, app.ServeOptions{
		Mode: "cp", ServiceID: "cp-2",
		StoreDSN:    storeDSN,
		AdminListen: cp2Admin, ControlListen: cp2Control,
		ReleaseGroup:    integrationGroup,
		TLSCertFile:     certificates.ServerCertPath,
		TLSKeyFile:      certificates.ServerKeyPath,
		TLSCAFile:       certificates.CAPath,
		WrappingKeyFile: wrappingKeyPath,
		ReadTimeout:     5 * time.Second, WriteTimeout: 5 * time.Second,
	})
	t.Cleanup(func() {
		stopProcess(t, cp1)
		stopProcess(t, cp2)
	})

	waitProcessStatus(t, adminClient, cp2AdminURL+"/healthz", cp2)

	controlURLs := "https://" + cp1Control + ",https://" + cp2Control
	dp1 := startProcess(t, dataPlaneOptions(
		"dp-1", integrationGroup, dp1Data, controlURLs, certificates,
	))
	cross := startProcess(t, dataPlaneOptions(
		"dp-cross", "other-group", crossData, controlURLs, certificates,
	))
	t.Cleanup(func() {
		stopProcess(t, dp1)
		stopProcess(t, cross)
	})
	waitProcessStatus(t, http.DefaultClient, "http://"+dp1Data+"/healthz", dp1)
	waitProcessStatus(t, http.DefaultClient, "http://"+crossData+"/healthz", cross)
	// Liveness is not readiness: without an applied plan and admission, /readyz
	// must remain unavailable.
	requireNotReady(t, "http://"+dp1Data+"/readyz")
	requireNotReady(t, "http://"+crossData+"/readyz")

	openStalledSession(t, adminClient, "https://"+cp1Control, "dp-2")
	revisions := putDeclarations(t, adminClient, cp1AdminURL, mockURL)
	releaseA := publish(
		t, adminClient, cp1AdminURL, "release-a", "", revisions,
	)
	waitControlStatus(t, adminClient, cp1AdminURL, func(status controlStatus) bool {
		return status.CommittedRevision == releaseA.CandidateRevision &&
			!status.Converged &&
			memberRevision(status, "dp-1") == releaseA.CandidateRevision &&
			memberRevision(status, "dp-2") == ""
	})

	dp2 := startProcess(t, dataPlaneOptions(
		"dp-2", integrationGroup, dp2Data, controlURLs, certificates,
	))
	t.Cleanup(func() { stopProcess(t, dp2) })
	waitStatus(t, http.DefaultClient, "http://"+dp2Data+"/healthz")
	waitControlStatus(t, adminClient, cp1AdminURL, func(status controlStatus) bool {
		return status.CommittedRevision == releaseA.CandidateRevision &&
			status.Converged &&
			memberRevision(status, "dp-1") == releaseA.CandidateRevision &&
			memberRevision(status, "dp-2") == releaseA.CandidateRevision &&
			!slices.ContainsFunc(status.DataPlanes, func(member memberStatus) bool {
				return member.InstanceID == "dp-cross"
			})
	})

	assertCredentialReject(t, adminClient, "https://"+cp1Control)
	assertDiagnostics(t, adminClient, cp1AdminURL)
	assertInference(t, "http://"+dp1Data, mock)

	stopProcess(t, dp2)
	revisions.Route = updateRoute(t, adminClient, cp1AdminURL, revisions.Route)
	releaseB := publish(
		t,
		adminClient,
		cp1AdminURL,
		"release-b",
		releaseA.CandidateRevision,
		revisions,
	)
	waitControlStatus(t, adminClient, cp1AdminURL, func(status controlStatus) bool {
		return status.CommittedRevision == releaseA.CandidateRevision &&
			status.Candidate != nil &&
			status.Candidate.ReleaseID == releaseB.ID
	})

	stopProcess(t, cp1)
	dp2 = startProcess(t, dataPlaneOptions(
		"dp-2", integrationGroup, dp2Data, controlURLs, certificates,
	))
	waitControlStatus(t, adminClient, cp2AdminURL, func(status controlStatus) bool {
		return status.CommittedRevision == releaseB.CandidateRevision &&
			status.Converged &&
			memberRevision(status, "dp-1") == releaseB.CandidateRevision &&
			memberRevision(status, "dp-2") == releaseB.CandidateRevision
	})

	rotated := testutil.NewTestCertificates(t)
	rotateCertificates(t, certificates, rotated)
	rotatedAdminClient := mtlsClient(rotated.ClientTLSConfig())
	waitControlStatus(t, rotatedAdminClient, cp2AdminURL, func(status controlStatus) bool {
		return status.Converged &&
			status.CommittedRevision == releaseB.CandidateRevision
	})
	waitReady(t, "http://"+dp1Data+"/readyz")
	waitReady(t, "http://"+dp2Data+"/readyz")
}

type processHandle struct {
	process *testutil.ControlledProcess
	output  *bytes.Buffer
	stopped bool
}

func startProcess(t *testing.T, options app.ServeOptions) *processHandle {
	t.Helper()
	payload, err := json.Marshal(options)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	output := &bytes.Buffer{}
	process := testutil.NewControlledProcess(
		context.Background(),
		t,
		executable,
		"-test.run=^TestInferBraidProcess$",
	)
	process.SetEnv(append(
		os.Environ(),
		helperEnvironment+"=1",
		optionsEnvironment+"="+string(payload),
	))
	process.SetOutput(output, output)
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	return &processHandle{process: process, output: output}
}

func stopProcess(t *testing.T, handle *processHandle) {
	t.Helper()
	if handle == nil || handle.stopped {
		return
	}
	handle.stopped = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := handle.process.Stop(ctx); err != nil {
		t.Fatalf("stop process: %v output=%s", err, handle.output.String())
	}
}

func dataPlaneOptions(
	id, group, listen, controlURLs string,
	certificates *testutil.TestCertificates,
) app.ServeOptions {
	return app.ServeOptions{
		Mode: "dp", ServiceID: id,
		Listen: listen, ControlURL: controlURLs, ReleaseGroup: group,
		TLSCertFile: certificates.ClientCertPath,
		TLSKeyFile:  certificates.ClientKeyPath,
		TLSCAFile:   certificates.CAPath,
		ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
		AllowLoopback: true,
	}
}

type declarationRevisions struct {
	Entry string
	Route string
	Pool  string
}

func putDeclarations(
	t *testing.T,
	client *http.Client,
	adminURL, upstream string,
) declarationRevisions {
	t.Helper()
	entry := struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{
		EntrySpec: adminv1.EntrySpec{
			ReleaseGroup: integrationGroup,
			Listener:     "data", Host: "chat.example.test", PathPrefix: "/",
			MatchMode: "by_model",
			Protocol:  adminv1.PluginMount{Active: "openai-chat@builtin"},
		},
		AuthMode: "trusted",
	}
	route := adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}},
	}
	pool := adminv1.BackendPoolSpec{
		Kind:          "self_hosted",
		Protocol:      adminv1.PluginMount{Active: "openai-chat@builtin"},
		UpstreamModel: "mock-split", UpstreamAuth: "none",
		Capabilities: map[string]string{
			"operation": "openai.chat",
			"streaming": "true",
		},
		StaticEndpoints: []adminv1.Endpoint{{
			ID: "mock", Generation: "1", Address: upstream, Selectable: true,
		}},
	}
	return declarationRevisions{
		Entry: putDeclaration(
			t, client, adminURL+"/admin/v1/namespaces/default/entries/chat", "", entry,
		),
		Route: putDeclaration(
			t, client, adminURL+"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt", "", route,
		),
		Pool: putDeclaration(
			t, client, adminURL+"/admin/v1/namespaces/default/pools/pool-a", "", pool,
		),
	}
}

func updateRoute(
	t *testing.T,
	client *http.Client,
	adminURL, current string,
) string {
	t.Helper()
	route := adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}},
	}
	return putDeclaration(
		t,
		client,
		adminURL+"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt",
		current,
		route,
	)
}

func putDeclaration(
	t *testing.T,
	client *http.Client,
	target, ifMatch string,
	value any,
) string {
	t.Helper()
	response := adminRequest(t, client, http.MethodPut, target, ifMatch, value)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("PUT %s returned %d: %s", target, response.StatusCode, body)
	}
	var result struct {
		Meta adminv1.ResourceMeta `json:"meta"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	return result.Meta.Revision
}

func publish(
	t *testing.T,
	client *http.Client,
	adminURL, requestID, base string,
	revisions declarationRevisions,
) adminv1.Release {
	t.Helper()
	selections := []adminv1.ResourceSelection{
		{Namespace: "default", Kind: "Entry", Name: "chat", Revision: revisions.Entry},
		{Namespace: "default", Kind: "ModelRoute", Name: "mock-gpt", Revision: revisions.Route},
		{Namespace: "default", Kind: "BackendPool", Name: "pool-a", Revision: revisions.Pool},
	}
	response := adminRequest(
		t,
		client,
		http.MethodPost,
		adminURL+"/admin/v1/releases",
		"",
		adminv1.ReleaseRequest{
			RequestID: requestID, ReleaseGroup: integrationGroup,
			BaseRevision: base, Selections: selections,
		},
	)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("publish returned %d: %s", response.StatusCode, body)
	}
	var result adminv1.Release
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func adminRequest(
	t *testing.T,
	client *http.Client,
	method, target, ifMatch string,
	value any,
) *http.Response {
	t.Helper()
	var body io.Reader
	if value != nil {
		payload, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(payload)
	}
	request, err := http.NewRequestWithContext(
		context.Background(), method, target, body,
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+adminToken)
	request.Header.Set("Content-Type", "application/json")
	if ifMatch != "" {
		request.Header.Set("If-Match", ifMatch)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

type controlStatus struct {
	Candidate *struct {
		ReleaseID string `json:"releaseId"`
	} `json:"candidate"`
	CommittedRevision string         `json:"committedRevision"`
	Converged         bool           `json:"converged"`
	DataPlanes        []memberStatus `json:"dataPlanes"`
	Releases          map[string]struct {
		Status        string `json:"status"`
		FailureReason string `json:"failureReason"`
	} `json:"releases"`
}

type memberStatus struct {
	InstanceID      string `json:"instanceId"`
	AppliedRevision string `json:"appliedRevision"`
	State           string `json:"state"`
}

func waitControlStatus(
	t *testing.T,
	client *http.Client,
	adminURL string,
	accept func(controlStatus) bool,
) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var latest controlStatus
	var latestBody []byte
	for time.Now().Before(deadline) {
		request, _ := http.NewRequestWithContext(
			context.Background(),
			http.MethodGet,
			adminURL+"/admin/v1/status",
			nil,
		)
		request.Header.Set("Authorization", "Bearer "+adminToken)
		response, err := client.Do(request)
		if err == nil {
			latestBody, _ = io.ReadAll(response.Body)
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK &&
				json.Unmarshal(latestBody, &latest) == nil &&
				accept(latest) {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("control status did not converge: %+v body=%s", latest, latestBody)
}

func memberRevision(status controlStatus, instanceID string) string {
	for _, member := range status.DataPlanes {
		if member.InstanceID == instanceID {
			return member.AppliedRevision
		}
	}
	return ""
}

func openStalledSession(
	t *testing.T,
	client *http.Client,
	controlURL, instanceID string,
) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"messages": []syncv1.ControlMessage{{Hello: &syncv1.Hello{
			InstanceID:   instanceID,
			SyncVersions: []string{"sync/v1"},
			PlanVersions: []string{"plan/v1"},
			Capabilities: []string{
				"chat.v1@1", "plugin.auth@1", "static-endpoints@1",
			},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		controlURL+"/internal/control-sync/v1/exchange",
		bytes.NewReader(payload),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-InferBraid-Service-ID", instanceID)
	request.Header.Set("X-InferBraid-Release-Group", integrationGroup)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("stalled hello returned %d: %s", response.StatusCode, body)
	}
}

func assertCredentialReject(
	t *testing.T,
	client *http.Client,
	controlURL string,
) {
	t.Helper()
	payload, _ := json.Marshal(syncv1.GetVersionsRequest{
		PlanIdentity:       "unallocated",
		CredentialVersions: []string{"default/missing@v1"},
		SessionGeneration:  "replayed",
	})
	request, _ := http.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		controlURL+"/internal/credential-delivery/v1/get-versions",
		bytes.NewReader(payload),
	)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-InferBraid-Service-ID", "dp-1")
	request.Header.Set("X-InferBraid-Release-Group", integrationGroup)
	request.Header.Set("X-InferBraid-Connection-ID", "replayed")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("credential replay status = %d, want 403", response.StatusCode)
	}
}

func assertDiagnostics(t *testing.T, client *http.Client, adminURL string) {
	t.Helper()
	request, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		adminURL+"/admin/v1/diagnostics",
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	unauthorized, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthorized.Body.Close()
	if unauthorized.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized diagnostics status = %d", unauthorized.StatusCode)
	}
	response := adminRequest(
		t, client, http.MethodGet, adminURL+"/admin/v1/diagnostics", "", nil,
	)
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || len(body) > 1<<20 {
		t.Fatalf("diagnostics status=%d bytes=%d", response.StatusCode, len(body))
	}
	normalized := strings.ToLower(string(body))
	for _, forbidden := range []string{"authorization:", "configured-e2e-key", "ciphertext"} {
		if strings.Contains(normalized, strings.ToLower(forbidden)) {
			t.Fatalf("diagnostics exposed sensitive content %q", forbidden)
		}
	}
}

func assertInference(t *testing.T, dataURL string, mock *mockopenai.Server) {
	t.Helper()
	before := mock.ChatRequests.Load()
	payload := []byte(`{"model":"mock-gpt","messages":[{"role":"user","content":"hello"}]}`)
	request, _ := http.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		dataURL+"/v1/chat/completions",
		bytes.NewReader(payload),
	)
	request.Host = "chat.example.test"
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK || mock.ChatRequests.Load() != before+1 {
		t.Fatalf("inference status=%d body=%s calls=%d", response.StatusCode, body, mock.ChatRequests.Load())
	}
}

func rotateCertificates(
	t *testing.T,
	paths, rotated *testutil.TestCertificates,
) {
	t.Helper()
	for destination, source := range map[string]string{
		paths.CAPath:         rotated.CAPath,
		paths.ServerCertPath: rotated.ServerCertPath,
		paths.ServerKeyPath:  rotated.ServerKeyPath,
		paths.ClientCertPath: rotated.ClientCertPath,
		paths.ClientKeyPath:  rotated.ClientKeyPath,
	} {
		payload, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		//nolint:gosec // Both paths come from trusted temporary test fixtures.
		if err := os.WriteFile(destination, payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func mtlsClient(config *tls.Config) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   config,
			DisableKeepAlives: true,
		},
	}
}

func assertStoreDriver(
	t *testing.T, client *http.Client, adminURL, wantStore string,
) {
	t.Helper()
	response := adminRequest(
		t, client, http.MethodGet, adminURL+"/admin/v1/version", "", nil,
	)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("version status=%d body=%s", response.StatusCode, body)
	}
	var version struct {
		Store string `json:"store"`
	}
	if err := json.Unmarshal(body, &version); err != nil {
		t.Fatal(err)
	}
	if version.Store != wantStore {
		t.Fatalf("store driver = %q, want %q", version.Store, wantStore)
	}
}

func requireNotReady(t *testing.T, target string) {
	t.Helper()
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request) //nolint:gosec // Target is a test-owned loopback URL.
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("%s status = %d, want 503 (no applied/admitted plan)", target, response.StatusCode)
	}
}

func waitStatus(t *testing.T, client *http.Client, target string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(
			context.Background(), http.MethodGet, target, nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s did not return 200", target)
}

func waitProcessStatus(
	t *testing.T,
	client *http.Client,
	target string,
	process *processHandle,
) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(
			context.Background(), http.MethodGet, target, nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s did not return 200; process output=%s", target, process.output.String())
}

func waitReady(t *testing.T, target string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var latest []byte
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(
			context.Background(), http.MethodGet, target, nil,
		)
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			latest, _ = io.ReadAll(response.Body)
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("%s was not ready: %s", target, latest)
}

func reserveAddress(t *testing.T) string {
	t.Helper()
	var config net.ListenConfig
	listener, err := config.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func startMock(t *testing.T, mock *mockopenai.Server) string {
	t.Helper()
	var config net.ListenConfig
	listener, err := config.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{
		Handler:           mock.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	return fmt.Sprintf("http://%s", listener.Addr())
}
