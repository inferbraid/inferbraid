package e2e_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptrace"
	"path/filepath"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestMergedDrainWaitsForServingStream(t *testing.T) {
	barrier := mockopenai.NewBarrier()
	upstream := mockopenai.New(mockopenai.WithFinalFrameBarrier(barrier))
	upstreamURL := startMock(t, upstream)
	storePath := filepath.Join(t.TempDir(), "drain.db")
	process := startConfiguredProcess(t, storePath)
	t.Cleanup(func() { process.stop(t) })
	defer barrier.Release()
	client := &http.Client{Timeout: 5 * time.Second}
	revisions := putConfiguredDeclarations(t, client, process.adminURL, upstreamURL, upstreamURL, upstreamURL)
	published := publishPlan(t, client, process.adminURL, "drain-plan", "", revisions)
	waitAdmitted(t, client, process.adminURL, published.CandidateRevision)

	st, err := sqlite.Open(storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close(context.Background())
	c, err := release.OpenCoordinator(t.Context(), "configured-e2e", st, []string{"sync/v1"})
	if err != nil {
		t.Fatal(err)
	}
	member := c.Snapshot().Members["merged-dp"]
	stream := beginStream(t, client, process.dataURL, configuredAPIKey)
	defer stream.response.Body.Close()
	// Keep a second connection to the gateway alive before withdrawal, while
	// the first one carries the long stream.
	health, err := http.NewRequestWithContext(t.Context(), http.MethodGet, process.dataURL+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	idle, err := client.Do(health)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, idle.Body)
	idle.Body.Close()
	path := process.adminURL + "/admin/v1/withdrawals"
	var op adminv1.Withdrawal
	requestWithdrawal(t, client, http.MethodPost, path, adminv1.WithdrawalRequest{
		RequestID: "withdraw", ReleaseGroup: "configured-e2e", InstanceID: member.InstanceID,
		AdmissionGeneration: member.AdmissionGeneration, SessionGeneration: member.SessionGeneration,
		IngressCoverage: []string{"trusted-test-ingress"}, CoverageVersion: "1",
	}, http.StatusAccepted, &op)
	path += "/" + op.ID
	requestWithdrawal(t, client, http.MethodPut, path+"/ingress-confirmation", adminv1.Confirmation{
		RequestID: "handoff", Generation: "1", Evidence: "handoff",
	}, http.StatusOK, &op)

	waitWithdrawal := func(wantDrained bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			requestWithdrawal(t, client, http.MethodGet, path, nil, http.StatusOK, &op)
			if op.DataPlaneDraining && op.InstanceDrained == wantDrained {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("withdrawal = %+v, want draining with drained=%v", op, wantDrained)
	}
	waitWithdrawal(false)
	gotConn := make(chan httptrace.GotConnInfo, 1)
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			select {
			case gotConn <- info:
			default:
			}
		},
	})
	response := chat(ctx, t, client, process.dataURL, configuredAPIKey, false)
	defer response.Body.Close()
	if info := <-gotConn; !info.Reused {
		t.Fatal("expected the new request on a connection established before drain")
	}
	if response.StatusCode != http.StatusServiceUnavailable || upstream.ChatRequests.Load() != 1 {
		t.Fatalf("new request while draining: status=%d upstream calls=%d", response.StatusCode, upstream.ChatRequests.Load())
	}
	barrier.Release()
	if _, err := io.ReadAll(stream.response.Body); err != nil {
		t.Fatal(err)
	}
	waitWithdrawal(true)
}

func requestWithdrawal(t *testing.T, client *http.Client, method, path string, body any, status int, op *adminv1.Withdrawal) {
	t.Helper()
	response := adminRequest(t, client, method, path, "", body)
	defer response.Body.Close()
	if response.StatusCode != status {
		payload, _ := io.ReadAll(response.Body)
		t.Fatalf("withdrawal: status=%d body=%s", response.StatusCode, payload)
	}
	*op = adminv1.Withdrawal{}
	if err := json.NewDecoder(response.Body).Decode(op); err != nil {
		t.Fatal(err)
	}
}
