package integration_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

const (
	splitTelemetryDPID   = "dp-telemetry"
	splitTelemetryPrompt = "split-telemetry-prompt-do-not-persist-4c1f9b"
)

// TestSplitTelemetryIngestAndControlPlaneOutage verifies that an enabled split
// data plane sends redacted terminal events to the control-plane mTLS ingest
// endpoint asynchronously, and that new inference fails locally after the control
// plane disappears. It reuses the process harness from split_deployment_test.go.
func TestSplitTelemetryIngestAndControlPlaneOutage(t *testing.T) {
	certificates := testutil.NewTestCertificates(t)
	dir := t.TempDir()
	wrappingKeyPath := writeFixture(t, dir, "wrapping.key", bytes.Repeat([]byte{0x42}, 32))
	adminTokenPath := writeFixture(t, dir, "admin.token", []byte(adminToken))
	operatorTokenPath := writeFixture(t, dir, "operator.token", []byte(operatorToken))

	mock := mockopenai.New(mockopenai.WithInstanceID("split-telemetry-mock"))
	mockURL := startMock(t, mock)

	cpOptions := app.ServeOptions{
		Mode: "cp", Production: true, StoreDSN: "sqlite://" + filepath.Join(dir, "config.db"),
		ReleaseGroup: integrationGroup,
		TLSCertFile:  certificates.ServerCertPath, TLSKeyFile: certificates.ServerKeyPath,
		TLSCAFile:       certificates.CAPath,
		WrappingKeyFile: wrappingKeyPath, AdminTokenFile: adminTokenPath,
		OperatorTokenFile: operatorTokenPath,
		ReadTimeout:       5 * time.Second, WriteTimeout: 5 * time.Second,
		EnableTelemetry: true,
		TelemetryDSN:    "sqlite://" + filepath.Join(dir, "telemetry.db"),
	}
	adminTLS := certificates.ClientTLSConfigWithURIs(t, peerURI+"admin")
	adminClient := mtlsClient(adminTLS)
	probeClient := mtlsClient(certificates.ClientTLSConfigWithURIs(t, peerURI+"probe"))
	cp, cpAdminURL, cpControlURL := startControlProcess(t, cpOptions, "cp-telemetry")
	waitProcessStatus(t, probeClient, cpAdminURL+"/readyz", cp, http.StatusOK)
	waitProcessStatus(t, probeClient, cpControlURL+"/healthz", cp, http.StatusOK)
	assertSplitTelemetryEnabled(t, adminClient, cpAdminURL)

	dpOptions := dataPlaneOptions(t, splitTelemetryDPID, integrationGroup, cpControlURL, certificates)
	dpOptions.EnableTelemetry = true
	dp, dpURL := startDataProcess(t, dpOptions)
	dataClient := &http.Client{Timeout: 5 * time.Second}
	waitProcessStatus(t, dataClient, dpURL+"/healthz", dp, http.StatusOK)

	writer := machineClient(t, certificates)
	revisions := putDeclarations(t, writer, cpAdminURL, mockURL)
	release := publish(t, writer, cpAdminURL, "split-telemetry-release", "", revisions)
	waitAdminJSON(t, adminClient, cpAdminURL+"/admin/v1/status", "telemetry DP admitted the release", func(status controlStatus) bool {
		return status.CommittedRevision == release.CandidateRevision && status.Converged &&
			status.Summary.Registered == 1 && status.Summary.Admitted == 1 && status.Summary.Applied == 1
	})
	waitProcessStatus(t, dataClient, dpURL+"/readyz", dp, http.StatusOK)

	requestID, _ := sendSplitTelemetryInference(t, dataClient, dpURL, mock, splitTelemetryPrompt)
	rawLogs, row := waitSplitTelemetryLog(t, adminClient, cpAdminURL, requestID)
	assertSplitTelemetryRedaction(t, rawLogs, row, requestID)

	stopProcess(t, cp)
	waitProcessStatus(t, dataClient, dpURL+"/readyz", dp, http.StatusServiceUnavailable)
	start := time.Now()
	assertSplitBlocked(t, dataClient, dpURL, mock)
	elapsed := time.Since(start)
	// The ingest timeout is 2s; a request-path wait on the down control plane
	// would exceed this bound. A dropped asynchronous batch must not.
	if elapsed > 3*time.Second {
		t.Fatalf("inference after control-plane outage took %s, want no blocking above 3s", elapsed)
	}
}

func assertSplitTelemetryEnabled(t *testing.T, client *http.Client, adminURL string) {
	t.Helper()
	response := adminRequest(t, client, http.MethodGet, adminURL+"/admin/v1/telemetry/status", "", nil)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("telemetry status returned %d: %s", response.StatusCode, body)
	}
	var status struct {
		Enabled bool   `json:"enabled"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatal(err)
	}
	if !status.Enabled {
		t.Fatalf("control-plane telemetry is not enabled: %s", body)
	}
}

func sendSplitTelemetryInference(
	t *testing.T,
	client *http.Client,
	dataURL string,
	mock *mockopenai.Server,
	prompt string,
) (requestID string, elapsed time.Duration) {
	t.Helper()
	before := mock.ChatRequests.Load()
	payload, err := json.Marshal(map[string]any{
		"model": "mock-gpt",
		"messages": []map[string]string{
			{"role": "user", "content": prompt},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(
		t.Context(), http.MethodPost, dataURL+"/v1/chat/completions", bytes.NewReader(payload),
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = "chat.example.test"
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+callerToken)

	start := time.Now()
	response, err := client.Do(request)
	elapsed = time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || mock.ChatRequests.Load() != before+1 {
		t.Fatalf("inference status=%d body=%s calls=%d, want 200 and exactly one extra upstream call",
			response.StatusCode, body, mock.ChatRequests.Load())
	}
	requests := mock.Requests()
	if len(requests) == 0 {
		t.Fatal("mock recorded no upstream request")
	}
	last := requests[len(requests)-1]
	if last.Model != upstreamModelA || last.Header.Get("Authorization") != "" {
		t.Fatalf("upstream request model=%q authorization=%q, want %q without caller credentials",
			last.Model, last.Header.Get("Authorization"), upstreamModelA)
	}
	requestID = last.Header.Get("X-Request-ID")
	if requestID == "" {
		t.Fatal("upstream request did not carry a host-generated X-Request-ID")
	}
	return requestID, elapsed
}

type splitTelemetryLogRow struct {
	ID                int64  `json:"id"`
	RequestID         string `json:"requestId"`
	ReleaseGroup      string `json:"releaseGroup"`
	InstanceID        string `json:"instanceId"`
	Namespace         string `json:"namespace"`
	EntryID           string `json:"entryId"`
	RouteKey          string `json:"routeKey"`
	OperationID       string `json:"operationId"`
	PoolID            string `json:"poolId"`
	EndpointID        string `json:"endpointId"`
	Subject           string `json:"subject"`
	StatusCode        int    `json:"statusCode"`
	Result            string `json:"result"`
	UsageAvailability string `json:"usageAvailability"`
}

func waitSplitTelemetryLog(
	t *testing.T,
	client *http.Client,
	adminURL, requestID string,
) ([]byte, splitTelemetryLogRow) {
	t.Helper()
	target := adminURL + "/admin/v1/telemetry/logs?namespace=default&releaseGroup=" +
		url.QueryEscape(integrationGroup) + "&requestId=" + url.QueryEscape(requestID) + "&limit=10"
	deadline := time.Now().Add(15 * time.Second)
	for {
		response := adminRequest(t, client, http.MethodGet, target, "", nil)
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("telemetry logs returned %d: %s", response.StatusCode, body)
		}
		var page struct {
			Items []splitTelemetryLogRow `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("decode telemetry logs %s: %v", body, err)
		}
		if len(page.Items) > 0 {
			if len(page.Items) != 1 {
				t.Fatalf("request %s produced %d log rows, want exactly 1: %s", requestID, len(page.Items), body)
			}
			return body, page.Items[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("asynchronous split telemetry did not reach Admin for request %s: %s", requestID, body)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func assertSplitTelemetryRedaction(
	t *testing.T,
	rawLogs []byte,
	row splitTelemetryLogRow,
	requestID string,
) {
	t.Helper()
	if row.RequestID != requestID || row.StatusCode != http.StatusOK || row.Result != "completed" {
		t.Fatalf("telemetry row = %+v, want completed request %s with status 200", row, requestID)
	}
	// The ingest endpoint overwrites these fields from the DP's mTLS identity.
	if row.ReleaseGroup != integrationGroup || row.InstanceID != splitTelemetryDPID {
		t.Fatalf("telemetry identity = %s/%s, want %s/%s from the DP mTLS certificate",
			row.ReleaseGroup, row.InstanceID, integrationGroup, splitTelemetryDPID)
	}
	if row.Namespace != "default" || row.EntryID != "chat" || row.RouteKey != "mock-gpt" ||
		row.OperationID != "openai.chat" || row.Subject != "split-caller" {
		t.Fatalf("telemetry row has unexpected redacted metadata: %+v", row)
	}
	normalized := strings.ToLower(string(rawLogs))
	for _, forbidden := range []string{
		strings.ToLower(splitTelemetryPrompt), strings.ToLower(callerToken), "bearer ", `"prompt"`, `authorization`,
	} {
		if strings.Contains(normalized, forbidden) {
			t.Fatalf("telemetry logs exposed sensitive content %q: %s", forbidden, rawLogs)
		}
	}
}
