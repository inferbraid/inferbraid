package perf_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
	"github.com/inferbraid/inferbraid/tests/perf"
)

// TestRealModelProductionCandidate records a real-upstream run through the
// configured Core path. It deliberately skips without explicit environment;
// scripts/verify-production-candidate.sh treats that skip as a gate failure.
func TestRealModelProductionCandidate(t *testing.T) {
	upstream := candidateEnv(t, "INFERBRAID_UPSTREAM_URL")
	upstreamVersion := candidateEnv(t, "INFERBRAID_UPSTREAM_VERSION")
	secondUpstream := candidateEnv(t, "INFERBRAID_SECOND_UPSTREAM_URL")
	model := candidateEnv(t, "INFERBRAID_MODEL")
	upstreamKey := candidateEnv(t, "INFERBRAID_UPSTREAM_KEY")
	releaseVersion := candidateEnv(t, "INFERBRAID_RELEASE_VERSION")
	gatePath := candidateEnv(t, "INFERBRAID_PERF_GATE_FILE")
	binary := candidateEnv(t, "INFERBRAID_TEST_CORE_BINARY")
	workload, err := loadCandidateWorkload(gatePath, releaseVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workload.slots(); err != nil {
		t.Fatal(err)
	}
	propagation := time.Duration(envInt("INFERBRAID_REVOCATION_WAIT_SECONDS", 3)) * time.Second

	process := startCandidateBinary(t, binary, releaseVersion)
	report := runCandidateRoutes(t, process, model, upstream, secondUpstream, upstreamKey, workload, propagation)
	report.Evidence = "Real-model"
	report.ReleaseVersion = releaseVersion
	report.UpstreamVersionA = upstreamVersion
	report.UpstreamVersionB = os.Getenv("INFERBRAID_SECOND_UPSTREAM_VERSION")
	report.Gaps = []string{
		"One configured release group and two declared real upstream endpoints only.",
		"This merged fixture does not establish production topology or ingress/drain guarantees.",
		"Thresholds and recovery measurements are verified separately against the gate configuration.",
	}
	writeCandidateReport(t, report)
}

// Exercise the candidate release sequence with local mocks only. Never write
// real-model evidence for this in-process fixture.
func TestCandidateMockModelRoutes(t *testing.T) {
	for _, model := range []string{"mock", "mock-gpt"} {
		t.Run(model, func(t *testing.T) {
			a, b := mockopenai.New(), mockopenai.New()
			process := startMerged(t, filepath.Join(t.TempDir(), "core.db"), "")
			t.Cleanup(func() { process.stop(t) })
			workload := candidateWorkload{
				RequestRateRPS: 2, Concurrency: 2, WindowSeconds: 1, LongStreamShare: 0.5,
				InputTokenLengths: []int{8, 16}, OutputTokenLengths: []int{8, 16},
			}
			report := runCandidateRoutes(t, process, model, startMock(t, a), startMock(t, b), "mock-key", workload, time.Second)
			if report.Errors != 0 || report.Requests != 2 || a.ChatRequests.Load() != 2 || b.ChatRequests.Load() != 1 ||
				!report.FailoverOK || !report.RevocationBlockedBeforeUpstream || !report.RollbackKeptRevocation {
				t.Fatalf("mock route lifecycle: calls A=%d B=%d report=%+v", a.ChatRequests.Load(), b.ChatRequests.Load(), report)
			}
		})
	}
}

func runCandidateRoutes(
	t *testing.T, process *serveProcess, model, upstream, secondUpstream, upstreamKey string,
	workload candidateWorkload, propagation time.Duration,
) candidateReport {
	t.Helper()
	proxyAURL, proxyACalls := startCountingProxy(t, upstream)
	proxyBURL, proxyBCalls := startCountingProxy(t, secondUpstream)
	client, _ := newReuseClient()

	const credentialName = "real-candidate-credential"
	credentialResponse := adminRequest(t, client, http.MethodPut,
		process.admin+"/admin/v1/namespaces/default/credentials/"+credentialName, "",
		adminv1.CredentialWrite{Material: []byte("Bearer " + upstreamKey)})
	var credential adminv1.Credential
	credentialErr := json.NewDecoder(credentialResponse.Body).Decode(&credential)
	_ = credentialResponse.Body.Close()
	if credentialResponse.StatusCode/100 != 2 || credentialErr != nil ||
		len(credential.Versions) != 1 || credential.Meta.Revision == "" || credential.Versions[0].Version == "" {
		t.Fatalf("create candidate credential: HTTP %d, decode: %v", credentialResponse.StatusCode, credentialErr)
	}

	authConfig := json.RawMessage(fmt.Sprintf(`{"keys":{%q:"real-candidate-user"}}`, perfAPIKey))
	entry := struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{
		EntrySpec: adminv1.EntrySpec{
			ReleaseGroup: perfGroup, Listener: "data", Host: perfHost, PathPrefix: "/",
			MatchMode: "by_model", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
			PrimaryAuth: &adminv1.PluginMount{Active: "api-key@builtin", Config: authConfig},
		},
		AuthMode: "public",
	}
	entryRevision := putDeclaration(t, client,
		process.admin+"/admin/v1/namespaces/default/entries/chat", "", entry)
	routeRevision := putDeclaration(t, client,
		process.admin+"/admin/v1/namespaces/default/entries/chat/routes/"+model, "",
		adminv1.ModelRouteSpec{
			Model: model, OperationID: "openai.chat",
			Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}, {Pool: "pool-b", Weight: 0}},
		})
	poolARevision := putDeclaration(t, client,
		process.admin+"/admin/v1/namespaces/default/pools/pool-a", "",
		realPoolSpec(proxyAURL, model, credentialName))
	poolBRevision := putDeclaration(t, client,
		process.admin+"/admin/v1/namespaces/default/pools/pool-b", "",
		realPoolSpec(proxyBURL, model, credentialName))
	set := declarationSet{
		model: model,
		entry: entryRevision, route: routeRevision, poolA: poolARevision, poolB: poolBRevision,
	}
	credentialSelection := adminv1.ResourceSelection{
		Namespace: "default", Kind: "Credential", Name: credentialName, Revision: credential.Meta.Revision,
	}
	release := publishWithSelections(t, client, process.admin, "real-model-a", "",
		append(selections(set), credentialSelection))
	waitAdmitted(t, client, process.admin, release.CandidateRevision)

	var sampler *perf.Sampler
	if process.pid > 0 {
		sampler = perf.StartSampler(100*time.Millisecond, process.pid)
	}
	measured, err := workload.measure(t.Context(), client.Timeout, func(ctx context.Context, stream bool, inputLength, outputLength int) candidateSample {
		return candidateChat(ctx, client, process.dataURL, model, stream, inputLength, outputLength)
	})
	if sampler != nil {
		sampler.Stop()
		writeArrivalTrace(t, measured.samples, sampler.External())
	}
	if err != nil {
		t.Fatal(err)
	}
	stats := perf.Summarize(measured.samples, workload.window())
	if len(measured.tokens) == 0 {
		t.Fatal("configured workload produced no completed streams with text content")
	}
	firstTokenP99 := perf.Summarize(measured.tokens, workload.window()).FirstByteP99

	// Failover: publish a new revision whose only positive-weight pool is B.
	routeRevision = putDeclaration(t, client,
		process.admin+"/admin/v1/namespaces/default/entries/chat/routes/"+model, routeRevision,
		adminv1.ModelRouteSpec{
			Model: model, OperationID: "openai.chat",
			Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 0}, {Pool: "pool-b", Weight: 100}},
		})
	set.route = routeRevision
	beforeB := proxyBCalls.Load()
	switched := publishWithSelections(t, client, process.admin, "real-model-b",
		release.CandidateRevision, append(selections(set), credentialSelection))
	waitAdmitted(t, client, process.admin, switched.CandidateRevision)
	if sample := candidateChat(context.Background(), client, process.dataURL, model, false, 16, 16); sample.Err != nil {
		t.Fatalf("post-failover chat: %v", sample.Err)
	}
	failoverOK := proxyBCalls.Load() > beforeB
	if !failoverOK {
		t.Fatal("new revision did not reach the second real upstream")
	}

	// Revocation: revoke the loaded credential version and assert that a new
	// attempt is rejected before either counting proxy records an upstream call.
	versionID := "default/" + credentialName + "@" + credential.Versions[0].Version
	revocation := adminv1.RevocationRequest{
		RequestID: "real-candidate-revocation", ReleaseGroup: perfGroup,
		Kind: "credential", VersionID: versionID,
	}
	response := adminRequest(t, client, http.MethodPost,
		process.admin+"/admin/v1/revocations", "", revocation)
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("revocation status=%d body=%s", response.StatusCode, body)
	}
	time.Sleep(propagation)
	beforeRevokedA, beforeRevokedB := proxyACalls.Load(), proxyBCalls.Load()
	revokedSample := candidateChat(context.Background(), client, process.dataURL, model, false, 16, 16)
	revocationOK := revokedSample.Err != nil &&
		proxyACalls.Load() == beforeRevokedA && proxyBCalls.Load() == beforeRevokedB
	if !revocationOK {
		t.Fatalf("revocation did not block before upstream: err=%v callsA=%d callsB=%d",
			revokedSample.Err, proxyACalls.Load()-beforeRevokedA, proxyBCalls.Load()-beforeRevokedB)
	}

	// Rollback as a new revision must reject the revoked credential before warmup.
	rollback := adminRequest(t, client, http.MethodPost, process.admin+"/admin/v1/releases", "",
		adminv1.ReleaseRequest{
			RequestID: "real-model-rollback", ReleaseGroup: perfGroup,
			BaseRevision: switched.CandidateRevision, Selections: append(selections(set), credentialSelection),
		})
	rollbackBody, _ := io.ReadAll(rollback.Body)
	_ = rollback.Body.Close()
	// A missing ModelRoute also returns 422. Verify which dependency failed.
	var rejection adminv1.APIError
	if rollback.StatusCode != http.StatusUnprocessableEntity || json.Unmarshal(rollbackBody, &rejection) != nil ||
		rejection.Code != "dependency_unsatisfied" || len(rejection.Issues) != 1 ||
		rejection.Issues[0].Code != "dependency_revoked" || strings.Contains(string(rollbackBody), versionID) {
		t.Fatalf("revoked rollback status=%d body=%s", rollback.StatusCode, rollbackBody)
	}
	waitAdmitted(t, client, process.admin, switched.CandidateRevision)
	beforeRollbackA, beforeRollbackB := proxyACalls.Load(), proxyBCalls.Load()
	rollbackSample := candidateChat(context.Background(), client, process.dataURL, model, false, 16, 16)
	rollbackOK := rollbackSample.Err != nil &&
		proxyACalls.Load() == beforeRollbackA && proxyBCalls.Load() == beforeRollbackB
	if !rollbackOK {
		t.Fatalf("rollback revived revoked credential: err=%v callsA=%d callsB=%d",
			rollbackSample.Err, proxyACalls.Load()-beforeRollbackA, proxyBCalls.Load()-beforeRollbackB)
	}

	if !stats.Complete(stats.N) {
		t.Errorf("incomplete workload: %d failures among %d planned arrivals", stats.Errors, stats.N)
	}
	return candidateReport{
		Model: model, Workload: workload, Window: workload.window().String(), Requests: stats.N,
		ThroughputRPS: stats.Throughput, FirstByteP50: stats.FirstByteP50.String(),
		LatencyP99: stats.LatencyP99.String(), Errors: stats.Errors,
		FirstTokenP99Ms: float64(firstTokenP99) / float64(time.Millisecond),
		ErrorRate:       float64(stats.Errors) / float64(stats.N),
		Streams:         measured.streams, StreamCuts: measured.streamCuts,
		StreamCutRate:  float64(measured.streamCuts) / float64(measured.streams),
		UpstreamCallsA: proxyACalls.Load(), UpstreamCallsB: proxyBCalls.Load(),
		FailoverOK: failoverOK, RevocationBlockedBeforeUpstream: revocationOK,
		RollbackKeptRevocation: rollbackOK,
		InputLengths:           workload.InputTokenLengths, OutputLengths: workload.OutputTokenLengths,
	}
}

type candidateReport struct {
	Evidence                        string            `json:"evidence"`
	ReleaseVersion                  string            `json:"releaseVersion"`
	UpstreamVersionA                string            `json:"upstreamVersionA"`
	UpstreamVersionB                string            `json:"upstreamVersionB"`
	Model                           string            `json:"model"`
	Workload                        candidateWorkload `json:"workload"`
	Window                          string            `json:"window"`
	Requests                        int               `json:"requests"`
	ThroughputRPS                   float64           `json:"throughputRps"`
	FirstByteP50                    string            `json:"firstByteP50"`
	LatencyP99                      string            `json:"latencyP99"`
	Errors                          int               `json:"errors"`
	FirstTokenP99Ms                 float64           `json:"firstTokenP99Ms"`
	ErrorRate                       float64           `json:"errorRate"`
	Streams                         int               `json:"streams"`
	StreamCuts                      int               `json:"streamCuts"`
	StreamCutRate                   float64           `json:"streamCutRate"`
	UpstreamCallsA                  int64             `json:"upstreamCallsA"`
	UpstreamCallsB                  int64             `json:"upstreamCallsB"`
	FailoverOK                      bool              `json:"failoverOk"`
	RevocationBlockedBeforeUpstream bool              `json:"revocationBlockedBeforeUpstream"`
	RollbackKeptRevocation          bool              `json:"rollbackKeptRevocation"`
	InputLengths                    []int             `json:"inputLengths"`
	OutputLengths                   []int             `json:"outputLengths"`
	Gaps                            []string          `json:"gaps"`
}

func startCandidateBinary(t *testing.T, binary, version string) *serveProcess {
	t.Helper()
	versionOutput, err := exec.CommandContext(t.Context(), binary, "version").Output() //nolint:gosec // Explicit candidate binary validated by the gate.
	if err != nil {
		t.Fatalf("read candidate binary version: %v", err)
	}
	if actual := strings.TrimSpace(string(versionOutput)); actual != version {
		t.Fatalf("candidate binary version = %q, want %q", actual, version)
	}
	dataAddr, adminAddr, metricsAddr := reserveAddress(t), reserveAddress(t), reserveAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary, "serve", //nolint:gosec // Explicit candidate binary validated by the gate.
		"--store", "sqlite://"+filepath.Join(t.TempDir(), "real-candidate.db"),
		"--listen", dataAddr, "--admin-listen", adminAddr, "--metrics-addr", metricsAddr,
		"--release-group", perfGroup, "--allow-loopback", "--disable-dashboard")
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start candidate: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			err = nil // The candidate exited gracefully on the requested SIGTERM.
		}
		done <- err
	}()
	process := &serveProcess{pid: cmd.Process.Pid, cancel: cancel, errCh: done, dataURL: "http://" + dataAddr, admin: "http://" + adminAddr}
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: time.Second}
	waitHTTP(t, client, process.admin+"/healthz")
	waitHTTP(t, client, process.dataURL+"/healthz")
	return process
}

func realPoolSpec(address, model, credential string) adminv1.BackendPoolSpec {
	return adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		UpstreamModel: model, CredentialRef: credential,
		Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
		StaticEndpoints: []adminv1.Endpoint{{
			ID: "real", Generation: "real-1", Address: address, Selectable: true,
		}},
	}
}

func publishWithSelections(
	t *testing.T, client *http.Client, adminURL, requestID, base string,
	selections []adminv1.ResourceSelection,
) adminv1.Release {
	t.Helper()
	response := adminRequest(t, client, http.MethodPost, adminURL+"/admin/v1/releases", "",
		adminv1.ReleaseRequest{
			RequestID: requestID, ReleaseGroup: perfGroup,
			BaseRevision: base, Selections: selections,
		})
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("publish status=%d body=%s", response.StatusCode, body)
	}
	var release adminv1.Release
	if err := json.Unmarshal(body, &release); err != nil {
		t.Fatal(err)
	}
	return release
}

func candidateChat(
	ctx context.Context, client *http.Client, dataURL, model string,
	stream bool, inputLength, outputLength int,
) (sample candidateSample) {
	payload := fmt.Sprintf(
		`{"model":%q,"stream":%t,"max_tokens":%d,"messages":[{"role":"user","content":%q}]}`,
		model, stream, outputLength, strings.Repeat("ctx", inputLength),
	)
	start := time.Now()
	defer func() { sample.Total = time.Since(start) }()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		dataURL+"/v1/chat/completions", bytes.NewReader([]byte(payload)))
	if err != nil {
		sample.Err = err
		return sample
	}
	request.Host = perfHost
	request.Header.Set("Authorization", "Bearer "+perfAPIKey)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		sample.Err = err
		return sample
	}
	defer response.Body.Close()
	sample.Err = readChat(response, stream, start, &sample.LatencySample)
	return sample
}

func startCountingProxy(t *testing.T, target string) (string, *atomic.Int64) {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil || parsed.Host == "" {
		t.Fatalf("invalid upstream URL %q", target)
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(parsed)
			pr.Out.Host = parsed.Host
			// Rewrite strips forwarding headers before this callback. Restore
			// the Director-path behavior: forward them and append the client IP.
			for _, name := range []string{"Forwarded", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-For"} {
				if values, ok := pr.In.Header[name]; ok {
					pr.Out.Header[name] = append([]string(nil), values...)
				}
			}
			if clientIP, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil {
				prior, ok := pr.Out.Header["X-Forwarded-For"]
				if !ok || prior != nil {
					if len(prior) > 0 {
						clientIP = strings.Join(prior, ", ") + ", " + clientIP
					}
					pr.Out.Header.Set("X-Forwarded-For", clientIP)
				}
			}
		},
	}
	var count atomic.Int64
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			count.Add(1)
			proxy.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	return "http://" + listener.Addr().String(), &count
}

func candidateEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Skipf("SKIP real-model candidate: %s is not set", name)
	}
	return value
}

func evidenceDir(t *testing.T) string {
	t.Helper()
	dir := candidateReportDir(t)
	if err := os.MkdirAll(filepath.Clean(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !withinPerfRoots(resolvedDir, perfRoots(t)...) {
		t.Fatalf("evidence directory %q resolves outside the local roots", dir)
	}
	return resolvedDir
}

func writeArrivalTrace(t *testing.T, samples []perf.LatencySample, external []perf.ResourcePoint) {
	t.Helper()
	raw, err := json.Marshal(struct {
		Arrivals []perf.LatencySample
		External []perf.ResourcePoint
	}{samples, external})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evidenceDir(t), "ARRIVALS.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	} //nolint:gosec // Validated evidence root.
}

func writeCandidateReport(t *testing.T, report candidateReport) {
	t.Helper()
	resolvedDir := evidenceDir(t)
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Clean(filepath.Join(resolvedDir, "REAL_MODEL_REPORT.json")), append(raw, '\n'), 0o600); err != nil { //nolint:gosec // Path is validated local; report values are candidate metadata.
		t.Fatal(err)
	}
	var markdown bytes.Buffer
	fmt.Fprintf(&markdown, "# Real-model candidate report\n\n")
	fmt.Fprintf(&markdown, "Evidence: **%s**. Skipped or missing values are not passes.\n\n", report.Evidence)
	fmt.Fprintf(&markdown, "| Field | Value |\n| --- | --- |\n")
	fmt.Fprintf(&markdown, "| Release | %s |\n", report.ReleaseVersion)
	fmt.Fprintf(&markdown, "| Upstream versions | %s / %s |\n", report.UpstreamVersionA, report.UpstreamVersionB)
	fmt.Fprintf(&markdown, "| Model | %s |\n", report.Model)
	fmt.Fprintf(&markdown, "| Window | %s |\n", report.Window)
	fmt.Fprintf(&markdown, "| Target arrival rate | %.2f rps |\n", report.Workload.RequestRateRPS)
	fmt.Fprintf(&markdown, "| Concurrency limit | %d |\n", report.Workload.Concurrency)
	fmt.Fprintf(&markdown, "| Configured stream share | %.4f |\n", report.Workload.LongStreamShare)
	fmt.Fprintf(&markdown, "| Requests | %d |\n", report.Requests)
	fmt.Fprintf(&markdown, "| Throughput | %.2f rps |\n", report.ThroughputRPS)
	fmt.Fprintf(&markdown, "| First byte P50 | %s |\n", report.FirstByteP50)
	fmt.Fprintf(&markdown, "| Latency P99 | %s |\n", report.LatencyP99)
	fmt.Fprintf(&markdown, "| Errors | %d (rate %.6f) |\n", report.Errors, report.ErrorRate)
	fmt.Fprintf(&markdown, "| First-token P99 | %.0f ms |\n", report.FirstTokenP99Ms)
	fmt.Fprintf(&markdown, "| Long streams | %d |\n", report.Streams)
	fmt.Fprintf(&markdown, "| Unexpected stream cuts | %d (rate %.6f) |\n", report.StreamCuts, report.StreamCutRate)
	fmt.Fprintf(&markdown, "| Upstream calls A/B | %d / %d |\n", report.UpstreamCallsA, report.UpstreamCallsB)
	fmt.Fprintf(&markdown, "| Failover reached pool B | %t |\n", report.FailoverOK)
	fmt.Fprintf(&markdown, "| Revocation blocked before upstream | %t |\n", report.RevocationBlockedBeforeUpstream)
	fmt.Fprintf(&markdown, "| Rollback kept revocation | %t |\n", report.RollbackKeptRevocation)
	markdown.WriteString("\n## Limits\n\n")
	for _, gap := range report.Gaps {
		fmt.Fprintf(&markdown, "- %s\n", gap)
	}
	if err := os.WriteFile(filepath.Clean(filepath.Join(resolvedDir, "REAL_MODEL_REPORT.md")), markdown.Bytes(), 0o600); err != nil { //nolint:gosec // Path is validated local; report values are candidate metadata.
		t.Fatal(err)
	}
}

func candidateReportDir(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("INFERBRAID_PERF_REPORT_DIR")
	if raw == "" {
		raw = "out"
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !withinPerfRoots(abs, perfRoots(t)...) {
		t.Fatalf("INFERBRAID_PERF_REPORT_DIR %q must be inside the working directory or temp directory", raw)
	}
	return abs
}

func perfRoots(t *testing.T) []string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tempDir := os.TempDir()
	roots := []string{cwd, tempDir}
	if resolved, err := filepath.EvalSymlinks(tempDir); err == nil && resolved != tempDir {
		roots = append(roots, resolved)
	}
	return roots
}

func withinPerfRoots(candidate string, roots ...string) bool {
	for _, root := range roots {
		rel, err := filepath.Rel(root, candidate)
		if err != nil {
			continue
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		return true
	}
	return false
}
