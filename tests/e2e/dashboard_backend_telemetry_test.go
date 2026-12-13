package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
	"github.com/inferbraid/inferbraid/tests/e2e/support"
)

// TestDashboardBackendTelemetryE2E exercises the merged --enable-telemetry
// pipeline against a local mockopenai upstream, then checks that the default
// (disabled) process has no telemetry side effects at all.
func TestDashboardBackendTelemetryE2E(t *testing.T) {
	t.Run("enabled", testDashboardBackendTelemetryEnabled)
	t.Run("disabled", testDashboardBackendTelemetryDisabled)
}

func testDashboardBackendTelemetryEnabled(t *testing.T) {
	first := mockopenai.NewBarrier()
	t.Cleanup(first.Release)
	fixture := support.StartMockOpenAI(t,
		mockopenai.WithInstanceID("telemetry-upstream"),
		mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "telemetry-ok"}),
		mockopenai.WithFirstFrameBarrier(first),
	)
	upstream, upstreamURL := fixture.Mock, fixture.URL

	storePath := filepath.Join(t.TempDir(), "telemetry-config.db")
	telemetryPath := filepath.Join(filepath.Dir(storePath), "inferbraid-telemetry.db")
	process := startTelemetryConfiguredProcess(t, storePath, true)
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: 8 * time.Second}
	adminURL := process.adminURL + "/admin/v1"
	adminBase := adminURL + "/namespaces/default"

	// 1. Control-plane probe before any declaration has been published.
	probeResponse := adminRequest(t, client, http.MethodPost,
		adminBase+"/diagnostics/probe-upstream", "", adminv1.ProbeUpstreamRequest{
			Kind: "self_hosted", Endpoint: upstreamURL, ProbePath: "/healthz", TimeoutMs: 2000,
		})
	defer probeResponse.Body.Close()
	probe := readAdminBody(t, probeResponse, http.StatusOK)
	var probeResult adminv1.ProbeUpstreamResponse
	if err := json.Unmarshal(probe, &probeResult); err != nil {
		t.Fatal(err)
	}
	if !probeResult.OK || probeResult.ProbeOrigin != "control-plane" || probeResult.StatusCode != http.StatusOK {
		t.Fatalf("probe result = %+v (%s)", probeResult, probe)
	}

	// 2. Batch-write route drafts (plus the standard entry/pool drafts).
	revisions := putConfiguredDeclarations(t, client, process.adminURL, upstreamURL, upstreamURL, upstreamURL)
	selected := selections(revisions)
	for _, routeName := range []string{"mock-gpt-alt", "mock-gpt-failover"} {
		spec := routeSpec(100, 0)
		spec.Model = routeName
		revision := putDeclaration(t, client, adminBase+"/entries/chat/routes/"+routeName, "", spec)
		selected = append(selected, adminv1.ResourceSelection{
			Namespace: "default", Kind: "ModelRoute", Name: routeName, Revision: revision,
		})
	}
	previewSelectedPlan(t, client, process.adminURL, "", selected)
	releaseA := publishSelectedPlan(t, client, process.adminURL, "telemetry-a", "", selected)
	waitAdmitted(t, client, process.adminURL, releaseA.CandidateRevision)

	// 3. One streaming success and one rejected authentication (zero upstream calls).
	// The gateway buffers headers until first content, so the barrier must be
	// released while beginStream is waiting for the response headers.
	go func() {
		<-first.Reached()
		// Hold the first frame briefly so TTFT is measurable in the log row.
		time.Sleep(25 * time.Millisecond)
		first.Release()
	}()
	stream := beginStream(t, client, process.dataURL)
	streamBody := stream.finish(t)
	if !bytes.Contains(streamBody, []byte("telemetry-ok")) || !bytes.Contains(streamBody, []byte("[DONE]")) {
		t.Fatalf("stream body = %s", streamBody)
	}
	beforeFailure := upstream.ChatRequests.Load()
	rejected := chat(context.Background(), t, client, process.dataURL, "wrong-key", false)
	failureBody, err := io.ReadAll(rejected.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = rejected.Body.Close()
	if rejected.StatusCode != http.StatusUnauthorized {
		t.Fatalf("auth failure status = %d body=%s", rejected.StatusCode, failureBody)
	}
	if upstream.ChatRequests.Load() != beforeFailure || beforeFailure != 1 {
		t.Fatalf("rejected authentication reached an upstream; calls = %d (want 1)", upstream.ChatRequests.Load())
	}

	// 4. Poll the read-only overview and logs until the asynchronous observer flushed.
	logsQuery := adminURL + "/telemetry/logs?namespace=default&releaseGroup=configured-e2e&limit=200"
	var page telemetryLogPage
	deadline := time.Now().Add(15 * time.Second)
	for {
		body := getAdminBody(t, client, logsQuery, http.StatusOK)
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("telemetry did not record both requests: %s", body)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(page.Items) != 2 {
		t.Fatalf("log rows = %d, want exactly 2: %+v", len(page.Items), page.Items)
	}
	var success, failure *telemetryLogRow
	for i := range page.Items {
		row := &page.Items[i]
		switch row.StatusCode {
		case http.StatusOK:
			success = row
		case http.StatusUnauthorized:
			failure = row
		}
	}
	if success == nil || failure == nil {
		t.Fatalf("missing success or failure log row: %+v", page.Items)
	}
	if success.Result != "completed" || success.Stream != true || success.TTFTMs <= 0 ||
		success.EndpointID != "a-healthy" || success.PoolID != "pool-a" ||
		success.RouteKey != "mock-gpt" || success.OperationID != "openai.chat" ||
		success.RequestID == "" || success.UsageAvailability != "reported" ||
		success.InputTokens == nil || *success.InputTokens != 8 ||
		success.OutputTokens == nil || *success.OutputTokens != 16 ||
		success.TotalTokens == nil || *success.TotalTokens != 24 {
		t.Fatalf("success log row = %+v", *success)
	}
	if failure.Result != "auth_failed" || failure.EndpointID != "" || failure.PoolID != "" ||
		failure.Stream || failure.TTFTMs != 0 || failure.UsageAvailability != "not_applicable" ||
		failure.InputTokens != nil || failure.OutputTokens != nil || failure.TotalTokens != nil ||
		failure.AttemptsSummary.FailureCount != 1 ||
		!containsString(failure.AttemptsSummary.FailureKinds, "auth_failed") {
		t.Fatalf("failure log row = %+v", *failure)
	}

	overviewQuery := adminURL + "/telemetry/overview?namespace=default&releaseGroup=configured-e2e"
	var overview telemetryOverview
	for deadline = time.Now().Add(15 * time.Second); ; {
		body := getAdminBody(t, client, overviewQuery, http.StatusOK)
		if err := json.Unmarshal(body, &overview); err != nil {
			t.Fatal(err)
		}
		if overview.Summary.TotalRequests >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("overview did not include both requests: %s", body)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if overview.Summary.TotalRequests != 2 || overview.Summary.SuccessRequests != 1 ||
		overview.Summary.Error4xx != 1 || overview.Summary.Error5xx != 0 ||
		overview.Summary.InputTokens != 8 || overview.Summary.OutputTokens != 16 ||
		overview.Summary.TotalTokens != 24 || overview.Summary.ReportedUsageCount != 1 ||
		overview.Summary.AvgTtftMs <= 0 || overview.Latency == nil || !overview.Latency.Exact ||
		overview.Latency.SampleSize != 2 || overview.Latency.P50TtftMs <= 0 {
		t.Fatalf("overview = %+v", overview)
	}
	if _, err := os.Stat(telemetryPath); err != nil {
		t.Fatalf("independent telemetry database was not created: %v", err)
	}

	// 5. A second release, then a rollback driven only by history selections.
	revisions.route = updateRouteWeights(t, client, process.adminURL, revisions.route, 0, 100)
	selectedB := selections(revisions)
	for _, routeName := range []string{"mock-gpt-alt", "mock-gpt-failover"} {
		for _, item := range selected {
			if item.Kind == "ModelRoute" && item.Name == routeName {
				selectedB = append(selectedB, item)
			}
		}
	}
	previewSelectedPlan(t, client, process.adminURL, releaseA.CandidateRevision, selectedB)
	releaseB := publishSelectedPlan(t, client, process.adminURL, "telemetry-b", releaseA.CandidateRevision, selectedB)
	waitAdmitted(t, client, process.adminURL, releaseB.CandidateRevision)

	historyURL := adminURL + "/releases?releaseGroup=configured-e2e&limit=100"
	var history adminv1.ReleaseHistoryList
	if err := json.Unmarshal(getAdminBody(t, client, historyURL, http.StatusOK), &history); err != nil {
		t.Fatal(err)
	}
	before := releaseHistoryByID(history)
	var rollback []adminv1.ResourceSelection
	for _, item := range history.Items {
		if item.CandidateRevision == releaseA.CandidateRevision {
			rollback = item.Selections
		}
	}
	if len(rollback) == 0 {
		t.Fatalf("history has no selections for %s: %+v", releaseA.CandidateRevision, history.Items)
	}
	previewSelectedPlan(t, client, process.adminURL, releaseB.CandidateRevision, rollback)
	releaseC := publishSelectedPlan(t, client, process.adminURL, "telemetry-rollback", releaseB.CandidateRevision, rollback)
	if releaseC.CandidateRevision == releaseA.CandidateRevision || releaseC.CandidateRevision == releaseB.CandidateRevision {
		t.Fatalf("rollback reused an old revision: %+v", releaseC)
	}
	waitAdmitted(t, client, process.adminURL, releaseC.CandidateRevision)
	var afterHistory adminv1.ReleaseHistoryList
	if err := json.Unmarshal(getAdminBody(t, client, historyURL, http.StatusOK), &afterHistory); err != nil {
		t.Fatal(err)
	}
	after := releaseHistoryByID(afterHistory)
	if len(after) != len(before)+1 {
		t.Fatalf("history size = %d, want %d: %+v", len(after), len(before)+1, afterHistory.Items)
	}
	for id, item := range before {
		if !reflect.DeepEqual(after[id], item) {
			t.Fatalf("rollback modified historical release %s: before=%+v after=%+v", id, item, after[id])
		}
	}
	if item, ok := after[releaseC.ID]; !ok || item.CandidateRevision != releaseC.CandidateRevision ||
		item.BaseRevision != releaseB.CandidateRevision ||
		(item.RequestID != "" && item.RequestID != "telemetry-rollback") {
		t.Fatalf("rollback release record = %+v (want id %q)", item, releaseC.ID)
	}

	// 6. Revocation list is readable and reflects the new fact.
	credentialResponse := adminRequest(t, client, http.MethodPut, adminBase+"/credentials/telemetry-probe", "",
		adminv1.CredentialWrite{Material: []byte("Bearer fixture-probe-secret")})
	defer credentialResponse.Body.Close()
	var credentialResult adminv1.Credential
	credentialBody := readAdminBody(t, credentialResponse, http.StatusOK)
	if err := json.Unmarshal(credentialBody, &credentialResult); err != nil {
		t.Fatal(err)
	}
	if len(credentialResult.Versions) != 1 {
		t.Fatalf("credential versions = %+v (%s)", credentialResult.Versions, credentialBody)
	}
	versionID := "default/telemetry-probe@" + credentialResult.Versions[0].Version
	postAndCheckRevocationHTTP(t, client, adminURL+"/revocations", adminv1.RevocationRequest{
		RequestID: "telemetry-revoke", ReleaseGroup: "configured-e2e", Kind: "credential", VersionID: versionID,
	}, http.StatusAccepted, "")
	var revocations adminv1.RevocationList
	if err := json.Unmarshal(getAdminBody(t, client,
		adminURL+"/revocations?releaseGroup=configured-e2e", http.StatusOK), &revocations); err != nil {
		t.Fatal(err)
	}
	if revocations.ReleaseGroup != "configured-e2e" || revocations.Watermark != 1 ||
		len(revocations.Records) != 1 || revocations.Records[0].VersionID != versionID ||
		revocations.Records[0].Kind != "credential" || revocations.Records[0].RevokedAt == "" {
		t.Fatalf("revocation list = %+v", revocations)
	}
}

func testDashboardBackendTelemetryDisabled(t *testing.T) {
	fixture := support.StartMockOpenAI(t, mockopenai.WithInstanceID("telemetry-disabled"))
	upstream, upstreamURL := fixture.Mock, fixture.URL
	storePath := filepath.Join(t.TempDir(), "no-telemetry-config.db")
	telemetryPath := filepath.Join(filepath.Dir(storePath), "inferbraid-telemetry.db")
	process := startTelemetryConfiguredProcess(t, storePath, false)
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}
	adminURL := process.adminURL + "/admin/v1"

	var status struct {
		Enabled bool   `json:"enabled"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(getAdminBody(t, client, adminURL+"/telemetry/status", http.StatusOK), &status); err != nil {
		t.Fatal(err)
	}
	if status.Enabled || status.Reason != "telemetry_disabled" {
		t.Fatalf("telemetry status = %+v", status)
	}
	for _, path := range []string{
		"/telemetry/overview", "/telemetry/logs", "/telemetry/caller-keys/stats",
	} {
		body := getAdminBody(t, client, adminURL+path, http.StatusServiceUnavailable)
		var apiErr adminv1.APIError
		if err := json.Unmarshal(body, &apiErr); err != nil || apiErr.Code != adminv1.ErrorUnavailable {
			t.Fatalf("%s error = %s (%v)", path, body, err)
		}
	}

	revisions := putConfiguredDeclarations(t, client, process.adminURL, upstreamURL, upstreamURL, upstreamURL)
	previewSelectedPlan(t, client, process.adminURL, "", selections(revisions))
	release := publishSelectedPlan(t, client, process.adminURL, "no-telemetry", "", selections(revisions))
	waitAdmitted(t, client, process.adminURL, release.CandidateRevision)
	response := chat(context.Background(), t, client, process.dataURL, configuredAPIKey, false)
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("mock-a")) {
		t.Fatalf("inference status = %d body=%s", response.StatusCode, body)
	}
	if upstream.ChatRequests.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", upstream.ChatRequests.Load())
	}
	if _, err := os.Stat(telemetryPath); !os.IsNotExist(err) {
		t.Fatalf("disabled telemetry created an independent database: %v", err)
	}
}

// startTelemetryConfiguredProcess mirrors startConfiguredProcess with the
// host-managed telemetry switch wired through app.ServeOptions.
func startTelemetryConfiguredProcess(t *testing.T, storePath string, enabled bool) *configuredProcess {
	t.Helper()
	dataAddr, adminAddr := reserveAddress(t), reserveAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- app.Serve(ctx, app.ServeOptions{
			StoreDSN:        "sqlite://" + storePath,
			Listen:          dataAddr,
			AdminListen:     adminAddr,
			ReleaseGroup:    "configured-e2e",
			ReadTimeout:     5 * time.Second,
			WriteTimeout:    5 * time.Second,
			AllowLoopback:   true,
			EnableTelemetry: enabled,
		})
	}()
	process := &configuredProcess{
		cancel: cancel, errCh: errCh,
		dataURL: "http://" + dataAddr, adminURL: "http://" + adminAddr,
	}
	waitHTTP(t, &http.Client{Timeout: time.Second}, process.adminURL+"/healthz")
	waitHTTP(t, &http.Client{Timeout: time.Second}, process.dataURL+"/healthz")
	return process
}

func previewSelectedPlan(
	t *testing.T, client *http.Client, adminURL, base string, selected []adminv1.ResourceSelection,
) {
	t.Helper()
	previewResponse := adminRequest(t, client, http.MethodPost, adminURL+"/admin/v1/releases/preview", "",
		adminv1.PreviewRequest{ReleaseGroup: "configured-e2e", BaseRevision: base, Selections: selected})
	defer previewResponse.Body.Close()
	readAdminBody(t, previewResponse, http.StatusOK)
}

func publishSelectedPlan(
	t *testing.T, client *http.Client, adminURL, requestID, base string, selected []adminv1.ResourceSelection,
) adminv1.Release {
	t.Helper()
	response := adminRequest(t, client, http.MethodPost, adminURL+"/admin/v1/releases", "",
		adminv1.ReleaseRequest{
			RequestID: requestID, ReleaseGroup: "configured-e2e",
			BaseRevision: base, Selections: selected,
		})
	defer response.Body.Close()
	body := readAdminBody(t, response, http.StatusAccepted)
	var release adminv1.Release
	if err := json.Unmarshal(body, &release); err != nil {
		t.Fatal(err)
	}
	return release
}

func getAdminBody(t *testing.T, client *http.Client, target string, status int) []byte {
	t.Helper()
	response := adminRequest(t, client, http.MethodGet, target, "", nil)
	defer response.Body.Close()
	return readAdminBody(t, response, status)
}

func readAdminBody(t *testing.T, response *http.Response, status int) []byte {
	t.Helper()
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status {
		t.Fatalf("%s %s: HTTP %d, want %d; body=%s", response.Request.Method, response.Request.URL,
			response.StatusCode, status, body)
	}
	return body
}

func releaseHistoryByID(list adminv1.ReleaseHistoryList) map[string]adminv1.ReleaseHistoryItem {
	out := make(map[string]adminv1.ReleaseHistoryItem, len(list.Items))
	for _, item := range list.Items {
		out[item.ID] = item
	}
	return out
}

type telemetryLogRow struct {
	ID                int64  `json:"id"`
	RequestID         string `json:"requestId"`
	RouteKey          string `json:"routeKey"`
	OperationID       string `json:"operationId"`
	PoolID            string `json:"poolId"`
	EndpointID        string `json:"endpointId"`
	StatusCode        int    `json:"statusCode"`
	Result            string `json:"result"`
	Stream            bool   `json:"stream"`
	TTFTMs            int64  `json:"ttftMs"`
	DurationMs        int64  `json:"durationMs"`
	UsageAvailability string `json:"usageAvailability"`
	UsageSemantics    string `json:"usageSemantics"`
	InputTokens       *int64 `json:"inputTokens"`
	OutputTokens      *int64 `json:"outputTokens"`
	TotalTokens       *int64 `json:"totalTokens"`
	AttemptsSummary   struct {
		FailureCount int      `json:"failureCount"`
		FailureKinds []string `json:"failureKinds"`
	} `json:"attemptsSummary"`
}

func containsString(values []string, want string) bool {
	return slices.Contains(values, want)
}

type telemetryLogPage struct {
	Items      []telemetryLogRow `json:"items"`
	NextCursor int64             `json:"nextCursor"`
}

type telemetryOverview struct {
	Summary struct {
		TotalRequests      int64 `json:"totalRequests"`
		SuccessRequests    int64 `json:"successRequests"`
		Error4xx           int64 `json:"error4xx"`
		Error5xx           int64 `json:"error5xx"`
		InputTokens        int64 `json:"inputTokens"`
		OutputTokens       int64 `json:"outputTokens"`
		TotalTokens        int64 `json:"totalTokens"`
		ReportedUsageCount int64 `json:"reportedUsageCount"`
		MissingUsageCount  int64 `json:"missingUsageCount"`
		AvgTtftMs          int64 `json:"avgTtftMs"`
	} `json:"summary"`
	Latency *struct {
		SampleSize int64 `json:"sampleSize"`
		P50TtftMs  int64 `json:"p50TtftMs"`
		Exact      bool  `json:"exact"`
	} `json:"latency"`
}
