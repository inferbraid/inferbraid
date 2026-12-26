package integration_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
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
	adminToken         = "fixture-split-admin-token"
	operatorToken      = "fixture-split-operator-token"
	callerToken        = "fixture-split-caller-key"
	postgresDSNEnv     = "INFERBRAID_TEST_POSTGRES_DSN"
	peerURI            = "spiffe://inferbraid.com/"
	upstreamModelA     = "mock-split-a"
	upstreamModelB     = "mock-split-b"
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
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		t.Fatal("PostgreSQL integration DSN must be a postgres:// or postgresql:// URL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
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
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.ExecContext(ctx, fmt.Sprintf("DROP SCHEMA %q CASCADE", schema)); err != nil {
			t.Errorf("drop isolated schema: %v", err)
		}
	})

	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func runSplitDeploymentMTLSFailoverAndGate(
	t *testing.T, storeDSN, wantStore string,
) {
	t.Helper()
	certificates := testutil.NewTestCertificates(t)
	dir := t.TempDir()
	wrappingKeyPath := writeFixture(t, dir, "wrapping.key", bytes.Repeat([]byte{0x42}, 32))
	adminTokenPath := writeFixture(t, dir, "admin.token", []byte(adminToken))
	operatorTokenPath := writeFixture(t, dir, "operator.token", []byte(operatorToken))

	mock := mockopenai.New(mockopenai.WithInstanceID("split-mock"))
	mockURL := startMock(t, mock)

	cpOptions := app.ServeOptions{
		Mode: "cp", Production: true, StoreDSN: storeDSN, ReleaseGroup: integrationGroup,
		TLSCertFile: certificates.ServerCertPath, TLSKeyFile: certificates.ServerKeyPath, TLSCAFile: certificates.CAPath,
		WrappingKeyFile: wrappingKeyPath, AdminTokenFile: adminTokenPath, OperatorTokenFile: operatorTokenPath,
		ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
	}
	adminTLS := certificates.ClientTLSConfigWithURIs(t, peerURI+"admin")
	adminClient := mtlsClient(adminTLS)
	probeClient := mtlsClient(certificates.ClientTLSConfigWithURIs(t, peerURI+"probe"))
	cp1, cp1AdminURL, cp1ControlURL := startControlProcess(t, cpOptions, "cp-1")
	waitProcessStatus(t, probeClient, cp1AdminURL+"/readyz", cp1, http.StatusOK)
	waitProcessStatus(t, probeClient, cp1ControlURL+"/healthz", cp1, http.StatusOK)
	cp2, cp2AdminURL, cp2ControlURL := startControlProcess(t, cpOptions, "cp-2")
	waitProcessStatus(t, probeClient, cp2AdminURL+"/readyz", cp2, http.StatusOK)
	waitProcessStatus(t, probeClient, cp2ControlURL+"/healthz", cp2, http.StatusOK)
	assertStoreDriver(t, adminClient, cp1AdminURL, wantStore)
	assertStoreDriver(t, adminClient, cp2AdminURL, wantStore)
	assertManagementRoles(t, certificates, adminClient, probeClient, cp1AdminURL, cp1ControlURL)
	readEvidence := sessionEvidenceReader(t, storeDSN)

	controlURLs := cp1ControlURL + "," + cp2ControlURL
	dp1Options := dataPlaneOptions(t, "dp-1", integrationGroup, controlURLs, certificates)
	dp2Options := dataPlaneOptions(t, "dp-2", integrationGroup, controlURLs, certificates)
	crossOptions := dataPlaneOptions(t, "dp-cross", "other-group", controlURLs, certificates)
	dp1, dp1URL := startDataProcess(t, dp1Options)
	cross, crossURL := startDataProcess(t, crossOptions)
	dataClient := &http.Client{Timeout: 5 * time.Second}
	// Liveness is not readiness: without an applied plan and admission, /readyz
	// must remain unavailable. Wait for that endpoint first: the mock also
	// serves /healthz, but it does not serve the DP readiness endpoint.
	waitProcessStatus(t, dataClient, dp1URL+"/readyz", dp1, http.StatusServiceUnavailable)
	waitProcessStatus(t, dataClient, crossURL+"/readyz", cross, http.StatusServiceUnavailable)
	assertHTTPStatus(t, dataClient, dp1URL+"/healthz", "", http.StatusOK)
	assertHTTPStatus(t, dataClient, crossURL+"/healthz", "", http.StatusOK)

	dp2Client := mtlsClient(certificates.ClientTLSConfigWithURIs(t, dpPeerURI(integrationGroup, "dp-2")))
	stalledGeneration := openStalledSession(t, dp2Client, cp1ControlURL, "dp-2")
	writer := machineClient(t, certificates)
	revisions := putDeclarations(t, writer, cp1AdminURL, mockURL)
	rejected := adminRequest(t, adminClient, http.MethodPut, cp1AdminURL+"/admin/v1/namespaces/default/pools/pool-a", revisions.Pool, poolDeclaration(mockURL, upstreamModelB))
	_ = rejected.Body.Close()
	if rejected.StatusCode != 403 || mock.ChatRequests.Load() != 0 {
		t.Fatalf("protected pool overwrite: HTTP %d, model calls %d", rejected.StatusCode, mock.ChatRequests.Load())
	}
	releaseA := publish(t, writer, cp1AdminURL, "release-a", "", revisions)
	waitControlStatus(t, readEvidence, adminClient, cp1AdminURL, "release A committed but stalled DP has not applied", func(status controlStatus) bool {
		return status.CommittedRevision == releaseA.CandidateRevision &&
			!status.Converged &&
			status.member("dp-1").admitted(releaseA.CandidateRevision) &&
			status.member("dp-2").SessionGeneration == stalledGeneration &&
			status.member("dp-2").AppliedRevision == ""
	})

	dp2, dp2URL := startDataProcess(t, dp2Options)
	aStatus := waitControlStatus(t, readEvidence, adminClient, cp1AdminURL, "both DPs admitted release A", func(status controlStatus) bool {
		return status.admitted(releaseA.CandidateRevision) &&
			status.member("dp-2").SessionGeneration != stalledGeneration
	})
	waitProcessStatus(t, dataClient, dp1URL+"/readyz", dp1, http.StatusOK)
	waitProcessStatus(t, dataClient, dp2URL+"/readyz", dp2, http.StatusOK)

	dp1Client := mtlsClient(certificates.ClientTLSConfigWithURIs(t, dpPeerURI(integrationGroup, "dp-1")))
	assertHTTPStatus(t, dp1Client, cp1AdminURL+"/admin/v1/status", adminToken, http.StatusForbidden)
	assertCredentialReject(t, dp1Client, cp1ControlURL)
	assertDiagnostics(t, adminClient, cp1AdminURL)
	assertMachineProgress(t, writer, cp1AdminURL, releaseA)
	assertInference(t, dataClient, dp1URL, mock, "", "")
	assertInference(t, dataClient, dp1URL, mock, callerToken, upstreamModelA)

	stopProcess(t, dp2)
	revisions.Pool = putDeclaration(t, writer, cp1AdminURL+"/admin/v1/namespaces/default/pools/pool-a",
		revisions.Pool, poolDeclaration(mockURL, upstreamModelB))
	releaseB := publish(t, writer, cp1AdminURL, "release-b", releaseA.CandidateRevision, revisions)
	if releaseB.CandidateRevision == releaseA.CandidateRevision {
		t.Fatal("release B must change the plan revision")
	}
	waitAdminJSON(t, adminClient, cp2AdminURL+"/admin/v1/releases/"+url.PathEscape(releaseB.ID),
		"CP2 sees DP1 prepared and the offline DP2 still blocking the release", func(record adminv1.Release) bool {
			ledger := readEvidence()
			evidence := ledger.Releases[releaseB.ID]
			prepared, dp1Prepared := evidence.PreparedACKs["dp-1"]
			_, dp2Prepared := evidence.PreparedACKs["dp-2"]
			return record.State == "Warming" && len(record.Members) == 0 && dp1Prepared && !dp2Prepared &&
				prepared.SessionGeneration == aStatus.member("dp-1").SessionGeneration &&
				evidence.Gate["dp-2"].SessionGeneration == aStatus.member("dp-2").SessionGeneration
		})
	waitControlStatus(t, readEvidence, adminClient, cp2AdminURL, "CP2 sees the shared pending release while DP2 is down", func(status controlStatus) bool {
		return status.ServiceIdentity == "cp-2" && status.CommittedRevision == releaseA.CandidateRevision &&
			status.Candidate != nil &&
			status.Candidate.ReleaseID == releaseB.ID &&
			status.member("dp-2").SessionGeneration == aStatus.member("dp-2").SessionGeneration
	})
	assertInference(t, dataClient, dp1URL, mock, callerToken, upstreamModelA)

	stopProcess(t, cp1)
	dp2, dp2URL = startDataProcess(t, dp2Options)
	bStatus := waitControlStatus(t, readEvidence, adminClient, cp2AdminURL, "both DPs renew their sessions and are admitted after failover", func(status controlStatus) bool {
		return status.admitted(releaseB.CandidateRevision) && status.sessionsChangedSince(aStatus)
	})
	waitProcessStatus(t, dataClient, dp1URL+"/readyz", dp1, http.StatusOK)
	waitProcessStatus(t, dataClient, dp2URL+"/readyz", dp2, http.StatusOK)
	assertInference(t, dataClient, dp1URL, mock, callerToken, upstreamModelB)
	assertInference(t, dataClient, dp2URL, mock, callerToken, upstreamModelB)

	// Replace the CA without a trust overlap. The running DPs must become
	// unready with their old leaves and rejoin using new leaves with the same SANs.
	rotated := testutil.NewTestCertificates(t)
	replaceFixture(t, certificates.ServerCertPath, rotated.ServerCertPath)
	replaceFixture(t, certificates.ServerKeyPath, rotated.ServerKeyPath)
	replaceFixture(t, certificates.CAPath, rotated.CAPath)
	rotatedProbe := mtlsClient(rotated.ClientTLSConfigWithURIs(t, peerURI+"probe"))
	waitProcessStatus(t, rotatedProbe, cp2ControlURL+"/healthz", cp2, http.StatusOK)
	waitProcessStatus(t, rotatedProbe, cp2AdminURL+"/readyz", cp2, http.StatusOK)
	assertTLSRejected(t, adminClient, cp2AdminURL+"/readyz", true) // Old roots reject the new server.
	oldLeafNewRoots := adminTLS.Clone()
	oldLeafNewRoots.RootCAs = rotated.CAPool
	assertTLSRejected(t, mtlsClient(oldLeafNewRoots), cp2AdminURL+"/readyz", false) // New server rejects the old leaf.
	waitProcessStatus(t, dataClient, dp1URL+"/readyz", dp1, http.StatusServiceUnavailable)
	waitProcessStatus(t, dataClient, dp2URL+"/readyz", dp2, http.StatusServiceUnavailable)
	for _, endpoint := range []string{dp1URL, dp2URL} {
		assertSplitBlocked(t, dataClient, endpoint, mock)
	}
	for _, options := range []app.ServeOptions{dp1Options, dp2Options, crossOptions} {
		cert, key := rotated.ClientFilesWithURI(t, dpPeerURI(options.ReleaseGroup, options.ServiceID))
		replaceFixture(t, options.TLSCertFile, cert)
		replaceFixture(t, options.TLSKeyFile, key)
	}
	rotatedAdmin := mtlsClient(rotated.ClientTLSConfigWithURIs(t, peerURI+"admin"))
	waitControlStatus(t, readEvidence, rotatedAdmin, cp2AdminURL, "both live DPs rejoin after the CA and leaf rotation", func(status controlStatus) bool {
		return status.admitted(releaseB.CandidateRevision) && status.sessionsChangedSince(bStatus)
	})
	waitProcessStatus(t, dataClient, dp1URL+"/readyz", dp1, http.StatusOK)
	waitProcessStatus(t, dataClient, dp2URL+"/readyz", dp2, http.StatusOK)
	assertHTTPStatus(t, dataClient, crossURL+"/readyz", "", http.StatusServiceUnavailable)
	assertInference(t, dataClient, dp1URL, mock, callerToken, upstreamModelB)
	assertInference(t, dataClient, dp2URL, mock, callerToken, upstreamModelB)
}

type processHandle struct {
	process *testutil.ControlledProcess
	output  *bytes.Buffer
}

func startControlProcess(t *testing.T, options app.ServeOptions, id string) (handle *processHandle, adminURL, controlURL string) {
	t.Helper()
	admin, control := reserveAddress(t), reserveAddress(t)
	options.ServiceID, options.AdminListen, options.ControlListen = id, admin.Addr().String(), control.Addr().String()
	return startProcess(t, options, admin, control), "https://" + options.AdminListen, "https://" + options.ControlListen
}

func startDataProcess(t *testing.T, options app.ServeOptions) (handle *processHandle, dataURL string) {
	t.Helper()
	data := reserveAddress(t)
	options.Listen = data.Addr().String()
	return startProcess(t, options, data), "http://" + options.Listen
}

func startProcess(t *testing.T, options app.ServeOptions, reservations ...net.Listener) *processHandle {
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
	// Keep the kernel-assigned addresses reserved until just before the child
	// binds. In particular, do not reserve DP2's address before release A.
	for _, reservation := range reservations {
		if err := reservation.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	return &processHandle{process: process, output: output}
}

func stopProcess(t *testing.T, handle *processHandle) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := handle.process.Stop(ctx); err != nil {
		t.Fatalf("stop process: %v output=%s", err, handle.output.String())
	}
	if exit := <-handle.process.Exited(); exit.Err != nil {
		t.Fatalf("process exited with code %d: %v output=%s", exit.Code, exit.Err, handle.output.String())
	}
}

func dpPeerURI(group, id string) string { return peerURI + "dp/" + group + "/" + id }

func dataPlaneOptions(
	t *testing.T,
	id, group, controlURLs string,
	certificates *testutil.TestCertificates,
) app.ServeOptions {
	t.Helper()
	certPath, keyPath := certificates.ClientFilesWithURI(t, dpPeerURI(group, id))
	return app.ServeOptions{
		Mode: "dp", Production: true, ServiceID: id,
		ControlURL: controlURLs, ReleaseGroup: group,
		TLSCertFile: certPath,
		TLSKeyFile:  keyPath,
		TLSCAFile:   certificates.CAPath,
		ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second,
		AllowLoopback: true, // Only for the test-owned mock model listener.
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
			PrimaryAuth: &adminv1.PluginMount{
				Active: "api-key@builtin",
				Config: json.RawMessage(fmt.Sprintf(`{"callerKeys":[{"secret":%q,"subject":"split-caller"}]}`, callerToken)),
			},
		},
		AuthMode: "public",
	}
	route := adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}},
	}
	return declarationRevisions{
		Entry: putDeclaration(
			t, client, adminURL+"/admin/v1/namespaces/default/entries/chat", "", entry,
		),
		Route: putDeclaration(
			t, client, adminURL+"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt", "", route,
		),
		Pool: putDeclaration(
			t, client, adminURL+"/admin/v1/namespaces/default/pools/pool-a", "", poolDeclaration(upstream, upstreamModelA),
		),
	}
}

func poolDeclaration(upstream, model string) adminv1.BackendPoolSpec {
	return adminv1.BackendPoolSpec{
		Kind:          "self_hosted",
		Protocol:      adminv1.PluginMount{Active: "openai-chat@builtin"},
		UpstreamModel: model, UpstreamAuth: "none",
		Capabilities: map[string]string{
			"operation": "openai.chat",
			"streaming": "true",
		},
		StaticEndpoints: []adminv1.Endpoint{{
			ID: "mock", Generation: "1", Address: upstream, Selectable: true,
		}},
	}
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
	extra ...adminv1.ResourceSelection,
) adminv1.Release {
	t.Helper()
	selections := make([]adminv1.ResourceSelection, 0, 3+len(extra))
	selections = append(selections,
		adminv1.ResourceSelection{Namespace: "default", Kind: "Entry", Name: "chat", Revision: revisions.Entry},
		adminv1.ResourceSelection{Namespace: "default", Kind: "ModelRoute", Name: "mock-gpt", Revision: revisions.Route},
		adminv1.ResourceSelection{Namespace: "default", Kind: "BackendPool", Name: "pool-a", Revision: revisions.Pool},
	)
	response := adminRequest(
		t,
		client,
		http.MethodPost,
		adminURL+"/admin/v1/releases",
		"",
		adminv1.ReleaseRequest{
			RequestID: requestID, ReleaseGroup: integrationGroup,
			BaseRevision: base, Selections: append(selections, extra...),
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
	checkPublicProjection(t, body)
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
	if req, ok := value.(adminv1.ReleaseRequest); ok && req.PreviewRef == "" {
		value = testutil.PreviewSubmission(t, client, target, req, adminRequest)
	}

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
	ServiceIdentity string `json:"serviceIdentity"`
	Candidate       *struct {
		ReleaseID string `json:"releaseId"`
	} `json:"candidate"`
	CommittedRevision string                                      `json:"committedRevision"`
	Converged         bool                                        `json:"converged"`
	Summary           struct{ Registered, Applied, Admitted int } `json:"memberSummary"`
	members           map[string]memberStatus
}

type memberStatus struct {
	InstanceID          string `json:"instanceId"`
	SessionGeneration   string `json:"sessionGeneration"`
	AppliedRevision     string `json:"appliedRevision"`
	AdmissionGeneration string `json:"admissionGeneration"`
	AdmissionRevision   string `json:"admissionRevision"`
	State               string `json:"state"`
}

func (member memberStatus) admitted(revision string) bool {
	return member.SessionGeneration != "" && member.AdmissionGeneration != "" &&
		member.State == "Ready" && member.AppliedRevision == revision && member.AdmissionRevision == revision
}

func (status controlStatus) admitted(revision string) bool {
	return status.CommittedRevision == revision && status.Converged && status.Summary.Registered == 2 && status.Summary.Applied == 2 && status.Summary.Admitted == 2 && len(status.members) == 2 &&
		status.member("dp-1").admitted(revision) && status.member("dp-2").admitted(revision)
}

func (status controlStatus) sessionsChangedSince(previous controlStatus) bool {
	return status.member("dp-1").SessionGeneration != previous.member("dp-1").SessionGeneration &&
		status.member("dp-2").SessionGeneration != previous.member("dp-2").SessionGeneration
}

func (status controlStatus) member(instanceID string) memberStatus {
	return status.members[instanceID]
}

// Session evidence is read only from the disposable test store. The
// production Admin listener has no switch for requesting raw generations.
type sessionEvidence struct {
	Members  map[string]memberStatus
	Releases map[string]struct {
		Gate         map[string]memberStatus
		PreparedACKs map[string]syncv1.Prepared
	}
}

func sessionEvidenceReader(t *testing.T, dsn string) func() sessionEvidence {
	t.Helper()
	driver := "pgx"
	if path, ok := strings.CutPrefix(dsn, "sqlite://"); ok {
		driver = "sqlite"
		dsn = (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}).String()
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return func() sessionEvidence {
		t.Helper()
		var raw []byte
		err := db.QueryRowContext(t.Context(), `SELECT payload FROM objects WHERE namespace='_system' AND kind='release_group_state' AND name=$1`, integrationGroup).Scan(&raw)
		if err != nil {
			t.Fatal(err)
		}
		var evidence sessionEvidence
		if err := json.Unmarshal(raw, &evidence); err != nil {
			t.Fatal(err)
		}
		return evidence
	}
}

func checkPublicProjection(t *testing.T, body []byte) {
	t.Helper()
	for _, key := range []string{"sessionGeneration", "admissionGeneration", "connectionGeneration", "instanceId", "dataPlanes", "preparedAcks", "drainProgress", "members"} {
		if bytes.Contains(body, []byte(`"`+key+`"`)) {
			t.Fatalf("private field %s returned by Admin", key)
		}
	}
}

func waitControlStatus(
	t *testing.T, readEvidence func() sessionEvidence,
	client *http.Client,
	adminURL, description string,
	accept func(controlStatus) bool,
) controlStatus {
	t.Helper()
	var observed controlStatus
	waitAdminJSON(t, client, adminURL+"/admin/v1/status", description, func(status controlStatus) bool {
		status.members = readEvidence().Members
		observed = status
		return status.Summary.Registered == len(status.members) && accept(status)
	})
	return observed
}

func waitAdminJSON[T any](t *testing.T, client *http.Client, target, description string, accept func(T) bool) T {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var latestBody []byte
	var latestErr error
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+adminToken)
		response, err := client.Do(request) //nolint:gosec // Target is a test-owned loopback URL.
		latestErr = err
		if err == nil {
			var status T
			latestBody, _ = io.ReadAll(response.Body)
			_ = response.Body.Close()
			checkPublicProjection(t, latestBody)
			if response.StatusCode == http.StatusOK &&
				json.Unmarshal(latestBody, &status) == nil &&
				accept(status) {
				t.Log(description)
				return status
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	var zero T
	t.Fatalf("%s: state not reached: request error=%v body=%s", description, latestErr, latestBody)
	return zero
}

func openStalledSession(
	t *testing.T,
	client *http.Client,
	controlURL, instanceID string,
) string {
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
	var result struct {
		Messages []syncv1.ControlMessage `json:"messages"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	for _, message := range result.Messages {
		if message.HelloAck != nil && message.HelloAck.SessionGeneration != "" {
			return message.HelloAck.SessionGeneration
		}
	}
	t.Fatal("stalled DP did not receive a session generation")
	return ""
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
		SessionGeneration:  "unbound",
	})
	for _, tt := range []struct{ id, group, reason string }{
		{"dp-1", integrationGroup, "credential_identity_denied"},
		{"dp-2", integrationGroup, "runtime_identity_denied"},
		{"dp-1", "other-group", "runtime_identity_denied"},
	} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
			controlURL+"/internal/credential-delivery/v1/get-versions", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-InferBraid-Service-ID", tt.id)
		request.Header.Set("X-InferBraid-Release-Group", tt.group)
		request.Header.Set("X-InferBraid-Connection-ID", "unbound")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Error string `json:"error"`
		}
		err = json.NewDecoder(response.Body).Decode(&result)
		_ = response.Body.Close()
		if response.StatusCode != http.StatusForbidden || err != nil || result.Error != tt.reason {
			t.Fatalf("credential delivery with claims %s/%s: status=%d reason=%q decode=%v; want 403 %s",
				tt.group, tt.id, response.StatusCode, result.Error, err, tt.reason)
		}
	}
}

func assertManagementRoles(
	t *testing.T,
	certificates *testutil.TestCertificates,
	adminClient, probeClient *http.Client,
	adminURL, controlURL string,
) {
	t.Helper()
	operator := mtlsClient(certificates.ClientTLSConfigWithURIs(t, peerURI+"operator"))
	legacy := mtlsClient(certificates.ClientTLSConfig())
	noCert := certificates.ClientTLSConfig()
	noCert.Certificates = nil
	assertTLSRejected(t, mtlsClient(noCert), adminURL+"/readyz", false)
	statusURL := adminURL + "/admin/v1/status"
	assertHTTPStatus(t, operator, statusURL, operatorToken, http.StatusOK)
	assertHTTPStatus(t, operator, statusURL, adminToken, http.StatusForbidden)
	assertHTTPStatus(t, operator, adminURL+"/admin/v1/diagnostics", operatorToken, http.StatusForbidden)
	assertHTTPStatus(t, adminClient, statusURL, operatorToken, http.StatusForbidden)
	assertHTTPStatus(t, probeClient, statusURL, adminToken, http.StatusForbidden)
	assertHTTPStatus(t, legacy, statusURL, adminToken, http.StatusForbidden)
	assertHTTPStatus(t, adminClient, controlURL+"/healthz", "", http.StatusForbidden)
}

func assertHTTPStatus(t *testing.T, client *http.Client, target, token string, want int) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request) //nolint:gosec // Target is a test-owned loopback URL.
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("%s returned %d, want %d: %s", target, response.StatusCode, want, body)
	}
}

func assertTLSRejected(t *testing.T, client *http.Client, target string, rejectServerCert bool) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request) //nolint:gosec // Target is a test-owned loopback URL.
	if err == nil {
		_ = response.Body.Close()
		t.Fatalf("%s reached HTTP (status %d), want TLS rejection", target, response.StatusCode)
	}
	if rejectServerCert {
		if _, ok := errors.AsType[x509.UnknownAuthorityError](err); !ok {
			t.Fatalf("%s: want an untrusted server certificate error, got %v", target, err)
		}
	} else if alert, ok := errors.AsType[*net.OpError](err); !ok || alert.Op != "remote error" {
		t.Fatalf("%s: want a TLS alert from the server, got %v", target, err)
	}
}

// Verify the aggregate admission proof on the machine listener with two DPs.
func assertMachineProgress(t *testing.T, writer *http.Client, adminURL string, published adminv1.Release) {
	t.Helper()
	res := adminRequest(t, writer, http.MethodGet, adminURL+"/admin/v1/release-groups/"+integrationGroup+"/status", "", nil)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	var view struct {
		ReleaseGroup, CommittedRevision, CommittedPlanDigest string
		Admission                                            adminv1.GroupAdmission
		Members                                              map[string]json.RawMessage
	}
	if err != nil || res.StatusCode != http.StatusOK || json.Unmarshal(body, &view) != nil ||
		view.ReleaseGroup != integrationGroup || published.CandidateRevision == "" || view.CommittedRevision != published.CandidateRevision ||
		published.PlanDigest == "" || view.CommittedPlanDigest != published.PlanDigest ||
		view.Admission.AdmittedMembers != 2 || view.Admission.AppliedMembers != 2 || len(view.Members) != 0 {
		t.Fatalf("missing aggregate proof for two admitted DPs: status=%d err=%v", res.StatusCode, err)
	}
	for _, marker := range []string{"dp-1", "dp-2", "sessionGeneration", "admissionGeneration", "admissionRevision", "connectionGeneration", "instanceId", "preparedAcks", "dataPlanes", "receipt-"} {
		if bytes.Contains(body, []byte(marker)) {
			t.Fatalf("machine response included %q", marker)
		}
	}
}

func assertDiagnostics(t *testing.T, client *http.Client, adminURL string) {
	t.Helper()
	assertHTTPStatus(t, client, adminURL+"/admin/v1/diagnostics", "", http.StatusUnauthorized)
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
	checkPublicProjection(t, body)
	normalized := strings.ToLower(string(body))
	for _, forbidden := range []string{"authorization:", adminToken, operatorToken, callerToken, "ciphertext"} {
		if strings.Contains(normalized, strings.ToLower(forbidden)) {
			t.Fatalf("diagnostics exposed sensitive content %q", forbidden)
		}
	}
}

func assertSplitBlocked(t *testing.T, client *http.Client, dataURL string, mock *mockopenai.Server) {
	t.Helper()
	before := mock.ChatRequests.Load()
	response, err := client.Do(splitInferenceRequest(t, dataURL, callerToken))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable || mock.ChatRequests.Load() != before {
		t.Fatalf("isolated static caller: status=%d calls=%d, want 503 and zero extra calls", response.StatusCode, mock.ChatRequests.Load())
	}
}

func splitInferenceRequest(t *testing.T, dataURL, token string) *http.Request {
	t.Helper()
	payload := []byte(`{"model":"mock-gpt","messages":[{"role":"user","content":"hello"}]}`)
	request, _ := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		dataURL+"/v1/chat/completions",
		bytes.NewReader(payload),
	)
	request.Host = "chat.example.test"
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return request
}

// An empty model expects caller rejection, with no request reaching the mock.
func assertInference(t *testing.T, client *http.Client, dataURL string, mock *mockopenai.Server, token, wantModel string) {
	t.Helper()
	before := mock.ChatRequests.Load()
	request := splitInferenceRequest(t, dataURL, token)
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if wantModel == "" {
		if response.StatusCode != http.StatusUnauthorized || mock.ChatRequests.Load() != before {
			t.Fatalf("unauthorized inference status=%d body=%s calls=%d, want 401 and zero extra calls",
				response.StatusCode, body, mock.ChatRequests.Load())
		}
		return
	}
	if response.StatusCode != http.StatusOK || mock.ChatRequests.Load() != before+1 {
		t.Fatalf("inference status=%d body=%s calls=%d", response.StatusCode, body, mock.ChatRequests.Load())
	}
	requests := mock.Requests()
	if len(requests) == 0 || requests[len(requests)-1].Model != wantModel ||
		requests[len(requests)-1].Header.Get("Authorization") != "" {
		t.Fatalf("mock did not receive model %q without caller authorization: requests=%+v", wantModel, requests)
	}
}

func writeFixture(t *testing.T, dir, filename string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, filename)
	//nolint:gosec // All fixture paths are constructed in test-owned temporary directories.
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func replaceFixture(t *testing.T, destination, source string) {
	t.Helper()
	payload, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	// Each read sees a complete file while the live processes reload TLS.
	replacement := writeFixture(t, filepath.Dir(destination), filepath.Base(destination)+".next", payload)
	if err := os.Rename(replacement, destination); err != nil {
		t.Fatal(err)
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

func waitProcessStatus(
	t *testing.T,
	client *http.Client,
	target string,
	process *processHandle,
	want int,
) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var latestBody []byte
	var latestStatus int
	var latestErr error
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request) //nolint:gosec // Target is a test-owned loopback URL.
		latestErr = err
		if err == nil {
			latestStatus = response.StatusCode
			latestBody, _ = io.ReadAll(response.Body)
			_ = response.Body.Close()
			if latestStatus == want {
				return
			}
		}
		select {
		case exit := <-process.process.Exited():
			t.Fatalf("process for %s exited with code %d: %v output=%s", target, exit.Code, exit.Err, process.output.String())
		case <-ctx.Done():
			stopProcess(t, process)
			t.Fatalf("%s did not return %d: status=%d request error=%v body=%s output=%s",
				target, want, latestStatus, latestErr, latestBody, process.output.String())
		case <-ticker.C:
		}
	}
}

func reserveAddress(t *testing.T) net.Listener {
	t.Helper()
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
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

// machineClient keeps the Operator certificate and source headers off
// the separate administrator connection used for diagnostics and reads.
func machineClient(t *testing.T, certificates *testutil.TestCertificates) *http.Client {
	t.Helper()
	client := mtlsClient(certificates.ClientTLSConfigWithURIs(t, peerURI+"operator"))
	client.Transport = machineTransport{client.Transport}
	return client
}

type machineTransport struct{ http.RoundTripper }

func (m machineTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+operatorToken)
	if r.Method == http.MethodPut {
		gen := "1"
		if r.Header.Get("If-Match") != "" {
			gen = "2"
		}
		r.Header.Set(adminv1.HeaderSourceKind, adminv1.SourceKindCRD)
		r.Header.Set(adminv1.HeaderSourceExternalID, "fixture-"+strings.ReplaceAll(r.URL.Path, "/", "-"))
		r.Header.Set(adminv1.HeaderSourceGeneration, gen)
	}
	return m.RoundTripper.RoundTrip(r)
}
