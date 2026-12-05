package perf_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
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
	inputLengths := candidateInts(t, "INFERBRAID_INPUT_TOKEN_LENGTHS", 2)
	outputLengths := candidateInts(t, "INFERBRAID_OUTPUT_TOKEN_LENGTHS", 2)
	window := time.Duration(candidateInt(t, "INFERBRAID_MEASURE_WINDOW_SECONDS")) * time.Second
	concurrency := candidateInt(t, "INFERBRAID_MEASURE_CONCURRENCY")
	propagation := time.Duration(envInt("INFERBRAID_REVOCATION_WAIT_SECONDS", 3)) * time.Second

	proxyAURL, proxyACalls := startCountingProxy(t, upstream)
	proxyBURL, proxyBCalls := startCountingProxy(t, secondUpstream)

	process := startMerged(t, filepath.Join(t.TempDir(), "real-candidate.db"), "")
	t.Cleanup(func() { process.stop(t) })
	client, _ := newReuseClient()

	const credentialName = "real-candidate-credential"
	credentialRevision := putDeclaration(t, client,
		process.admin+"/admin/v1/namespaces/default/credentials/"+credentialName, "",
		adminv1.CredentialWrite{Material: []byte("Bearer " + upstreamKey)})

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
		entry: entryRevision, route: routeRevision, poolA: poolARevision, poolB: poolBRevision,
	}
	credentialSelection := adminv1.ResourceSelection{
		Namespace: "default", Kind: "Credential", Name: credentialName, Revision: credentialRevision,
	}
	release := publishWithSelections(t, client, process.admin, "real-model-a", "",
		append(selections(set), credentialSelection))
	waitAdmitted(t, client, process.admin, release.CandidateRevision)

	deadline := time.Now().Add(window)
	var mu sync.Mutex
	samples := make([]perf.LatencySample, 0, 256)
	var streams, streamCuts atomic.Int64
	var wg sync.WaitGroup
	for range concurrency {
		wg.Go(func() {
			for index := 0; time.Now().Before(deadline); index++ {
				stream := index%2 == 1
				inputLen := inputLengths[index%len(inputLengths)]
				outputLen := outputLengths[index%len(outputLengths)]
				sample := candidateChat(
					context.Background(), client, process.dataURL,
					model, stream, inputLen, outputLen,
				)
				if stream {
					streams.Add(1)
					if sample.Err != nil {
						streamCuts.Add(1)
					}
				}
				mu.Lock()
				samples = append(samples, sample)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(samples) == 0 {
		t.Fatal("real-model window produced no samples")
	}
	if streams.Load() == 0 {
		t.Fatal("real-model window produced no long-stream samples")
	}
	stats := perf.Summarize(samples, window)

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
	versionID := "default/" + credentialName + "@" + credentialRevision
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
	if rollback.StatusCode != http.StatusUnprocessableEntity {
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

	report := candidateReport{
		Evidence: "Real-model", ReleaseVersion: releaseVersion,
		UpstreamVersionA: upstreamVersion, UpstreamVersionB: os.Getenv("INFERBRAID_SECOND_UPSTREAM_VERSION"),
		Model: model, Window: window.String(), Requests: len(samples),
		ThroughputRPS: stats.Throughput, FirstByteP50: stats.FirstByteP50.String(),
		LatencyP99: stats.LatencyP99.String(), Errors: stats.Errors,
		FirstTokenP99Ms: float64(stats.FirstByteP99.Milliseconds()),
		ErrorRate:       float64(stats.Errors) / float64(len(samples)),
		Streams:         streams.Load(), StreamCuts: streamCuts.Load(),
		StreamCutRate:  float64(streamCuts.Load()) / float64(streams.Load()),
		UpstreamCallsA: proxyACalls.Load(), UpstreamCallsB: proxyBCalls.Load(),
		FailoverOK: failoverOK, RevocationBlockedBeforeUpstream: revocationOK,
		RollbackKeptRevocation: rollbackOK,
		InputLengths:           inputLengths, OutputLengths: outputLengths,
		Gaps: []string{
			"One configured release group and two declared real upstream endpoints only.",
			"Production topology, L7 drain and RTO/RPO are recorded by separate gates.",
			"Thresholds are checked by scripts/check-prod-gate-config.sh, not inferred from this run.",
		},
	}
	writeCandidateReport(t, report)
}

type candidateReport struct {
	Evidence                        string   `json:"evidence"`
	ReleaseVersion                  string   `json:"releaseVersion"`
	UpstreamVersionA                string   `json:"upstreamVersionA"`
	UpstreamVersionB                string   `json:"upstreamVersionB"`
	Model                           string   `json:"model"`
	Window                          string   `json:"window"`
	Requests                        int      `json:"requests"`
	ThroughputRPS                   float64  `json:"throughputRps"`
	FirstByteP50                    string   `json:"firstByteP50"`
	LatencyP99                      string   `json:"latencyP99"`
	Errors                          int      `json:"errors"`
	FirstTokenP99Ms                 float64  `json:"firstTokenP99Ms"`
	ErrorRate                       float64  `json:"errorRate"`
	Streams                         int64    `json:"streams"`
	StreamCuts                      int64    `json:"streamCuts"`
	StreamCutRate                   float64  `json:"streamCutRate"`
	UpstreamCallsA                  int64    `json:"upstreamCallsA"`
	UpstreamCallsB                  int64    `json:"upstreamCallsB"`
	FailoverOK                      bool     `json:"failoverOk"`
	RevocationBlockedBeforeUpstream bool     `json:"revocationBlockedBeforeUpstream"`
	RollbackKeptRevocation          bool     `json:"rollbackKeptRevocation"`
	InputLengths                    []int    `json:"inputLengths"`
	OutputLengths                   []int    `json:"outputLengths"`
	Gaps                            []string `json:"gaps"`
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
) perf.LatencySample {
	payload := fmt.Sprintf(
		`{"model":%q,"stream":%t,"max_tokens":%d,"messages":[{"role":"user","content":%q}]}`,
		model, stream, outputLength, strings.Repeat("ctx", inputLength),
	)
	start := time.Now()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		dataURL+"/v1/chat/completions", bytes.NewReader([]byte(payload)))
	if err != nil {
		return perf.LatencySample{Err: err}
	}
	request.Host = perfHost
	request.Header.Set("Authorization", "Bearer "+perfAPIKey)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return perf.LatencySample{Err: err}
	}
	defer response.Body.Close()
	first := make([]byte, 1)
	n, firstErr := response.Body.Read(first)
	firstByte := time.Duration(0)
	if n > 0 {
		firstByte = time.Since(start)
	}
	rest, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		return perf.LatencySample{
			FirstByte: firstByte, Total: time.Since(start),
			Err: fmt.Errorf("status=%d body=%s", response.StatusCode, rest),
		}
	}
	if firstErr != nil && firstErr != io.EOF {
		return perf.LatencySample{FirstByte: firstByte, Total: time.Since(start), Err: firstErr}
	}
	if firstByte == 0 {
		firstByte = time.Since(start)
	}
	var streamErr error
	if stream && !strings.Contains(string(rest), "[DONE]") {
		streamErr = fmt.Errorf("SSE ended without terminal frame")
	}
	return perf.LatencySample{FirstByte: firstByte, Total: time.Since(start), Err: streamErr}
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

func candidateInt(t *testing.T, name string) int {
	t.Helper()
	value, err := strconv.Atoi(candidateEnv(t, name))
	if err != nil || value <= 0 {
		t.Fatalf("%s must be a positive integer", name)
	}
	return value
}

func candidateInts(t *testing.T, name string, count int) []int {
	t.Helper()
	parts := strings.Split(candidateEnv(t, name), ",")
	if len(parts) != count {
		t.Fatalf("%s must contain %d comma-separated integers", name, count)
	}
	out := make([]int, 0, count)
	for _, part := range parts {
		value, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || value <= 0 {
			t.Fatalf("%s contains invalid value %q", name, part)
		}
		out = append(out, value)
	}
	return out
}

func writeCandidateReport(t *testing.T, report candidateReport) {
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
