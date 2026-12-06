package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestDynamicDiscoveryHotSwapE2E(t *testing.T) {
	podA := mockopenai.New(mockopenai.WithInstanceID("pod-a"))
	podB := mockopenai.New(mockopenai.WithInstanceID("pod-b"))
	podAURL := startMock(t, podA)
	podBURL := startMock(t, podB)

	storePath := filepath.Join(t.TempDir(), "dynamic-discovery.db")
	proc := startConfiguredProcess(t, storePath)
	t.Cleanup(func() { proc.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}

	credMeta := putResource(t, client, proc.adminURL+"/admin/v1/namespaces/default/credentials/up-cred", map[string]any{
		"material": []byte("Bearer upstream-secret"),
	})
	poolSpec := map[string]any{
		"kind":          "self_hosted",
		"protocol":      map[string]any{"active": "openai-chat@builtin"},
		"credentialRef": "up-cred",
		"capabilities":  map[string]string{"operation": "openai.chat", "streaming": "true"},
		"discovery": map[string]any{
			"source":   "selector",
			"selector": map[string]string{"app": "qwen3"},
			"port":     8000,
			"scheme":   "http",
		},
	}
	poolMeta := putResource(t, client, proc.adminURL+"/admin/v1/namespaces/default/pools/dyn-pool", poolSpec)
	entryMeta := putResource(t, client, proc.adminURL+"/admin/v1/namespaces/default/entries/chat", map[string]any{
		"authMode":     "public",
		"releaseGroup": "configured-e2e",
		"listener":     "data",
		"host":         configuredHost,
		"pathPrefix":   "/",
		"matchMode":    "by_model",
		"protocol":     map[string]any{"active": "openai-chat@builtin"},
		"primaryAuth": map[string]any{
			"active": "api-key@builtin",
			"config": map[string]any{
				"keys": map[string]string{configuredAPIKey: "caller-1"},
			},
		},
	})
	routeMeta := putResource(t, client, proc.adminURL+"/admin/v1/namespaces/default/entries/chat/routes/chat-route", map[string]any{
		"model":       "mock-gpt",
		"operationId": "openai.chat",
		"targets":     []map[string]any{{"pool": "dyn-pool", "weight": 100}},
		"l1Pipeline": map[string]any{
			"select": []map[string]any{{
				"active": "weighted@builtin",
				"config": map[string]any{"weights": map[string]int{"dyn-pool": 100}},
			}},
		},
	})

	selections := []adminv1.ResourceSelection{
		{Namespace: "default", Kind: "Credential", Name: "up-cred", Revision: credMeta.Revision},
		{Namespace: "default", Kind: "BackendPool", Name: "dyn-pool", Revision: poolMeta.Revision},
		{Namespace: "default", Kind: "Entry", Name: "chat", Revision: entryMeta.Revision},
		{Namespace: "default", Kind: "ModelRoute", Name: "chat-route", Revision: routeMeta.Revision},
	}
	relResp := callerKeyAdminReq(t, client, http.MethodPost, proc.adminURL+"/admin/v1/releases", "", map[string]any{
		"requestId":    "dyn-init",
		"releaseGroup": "configured-e2e",
		"selections":   selections,
	})
	if relResp.StatusCode != http.StatusAccepted && relResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(relResp.Body)
		t.Fatalf("publish status = %d body = %s", relResp.StatusCode, body)
	}
	var rel adminv1.Release
	if err := json.NewDecoder(relResp.Body).Decode(&rel); err != nil {
		t.Fatal(err)
	}
	_ = relResp.Body.Close()
	waitAdmitted(t, client, proc.adminURL, rel.CandidateRevision)

	// Locate the automatically created discovery binding for dyn-pool.
	listResp := callerKeyAdminReq(t, client, http.MethodGet, proc.adminURL+"/admin/v1/namespaces/default/discovery/bindings", "", nil)
	if listResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(listResp.Body)
		t.Fatalf("list bindings status = %d body = %s", listResp.StatusCode, body)
	}
	var listOut struct {
		Bindings []adminv1.DiscoveryBinding `json:"bindings"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&listOut); err != nil {
		t.Fatal(err)
	}
	_ = listResp.Body.Close()
	bindings := listOut.Bindings
	if len(bindings) != 1 {
		t.Fatalf("expected 1 discovery binding, got %+v", bindings)
	}
	binding := bindings[0]
	if binding.PoolUID != poolMeta.UID {
		t.Fatalf("binding poolUid = %q, want %q", binding.PoolUID, poolMeta.UID)
	}

	// 1. Before any endpoints are pushed, requests must fail closed with 503 and zero upstream calls.
	resp := chat(context.Background(), t, client, proc.dataURL, configuredAPIKey, false)
	defer resp.Body.Close()
	assertDiscoveryUnavailable(t, resp, "discovery_unknown")
	if podA.ChatRequests.Load() != 0 || podB.ChatRequests.Load() != 0 {
		t.Fatalf("expected 0 upstream calls before discovery, got a=%d b=%d", podA.ChatRequests.Load(), podB.ChatRequests.Load())
	}

	// 2. Claim writer lease and push Pod A.
	writerURL := fmt.Sprintf("%s/admin/v1/namespaces/default/discovery/bindings/%s/writer",
		proc.adminURL, binding.BindingID)
	takeoverResp := callerKeyAdminReq(t, client, http.MethodPut, writerURL, "", adminv1.SetWriterRequest{
		PoolUID:            binding.PoolUID,
		ExpectedGeneration: "0",
		WriterID:           "e2e-operator",
	})
	if takeoverResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(takeoverResp.Body)
		t.Fatalf("takeover status = %d body = %s", takeoverResp.StatusCode, body)
	}
	var lease adminv1.DiscoveryBinding
	if err := json.NewDecoder(takeoverResp.Body).Decode(&lease); err != nil {
		t.Fatal(err)
	}
	_ = takeoverResp.Body.Close()

	endpointsURL := fmt.Sprintf("%s/admin/v1/namespaces/default/discovery/bindings/%s/endpoints",
		proc.adminURL, binding.BindingID)
	observeURL := fmt.Sprintf("%s/admin/v1/namespaces/default/discovery/bindings/%s/observations",
		proc.adminURL, binding.BindingID)

	pushEndpoints := func(version string, roundID string, endpoints []adminv1.Endpoint) {
		t.Helper()
		payload := adminv1.ReplaceEndpointsRequest{
			PoolUID:            binding.PoolUID,
			WriterGeneration:   lease.WriterGeneration,
			InventoryVersion:   version,
			Endpoints:          endpoints,
			ObservationRoundID: roundID,
		}
		r := callerKeyAdminReq(t, client, http.MethodPut, endpointsURL, "", payload)
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(r.Body)
			t.Fatalf("replace endpoints status = %d body = %s", r.StatusCode, body)
		}
	}

	pushEndpoints("1", "", []adminv1.Endpoint{
		{ID: "pod-a", Generation: "1", Address: podAURL, Selectable: true},
	})

	// Wait for the data plane's pending refresh to arrive, then claim and acknowledge it.
	claimDeadline := time.Now().Add(5 * time.Second)
	var claimed adminv1.ObservationClaim
	for time.Now().Before(claimDeadline) {
		r := callerKeyAdminReq(t, client, http.MethodPost, observeURL, "", adminv1.ClaimObservationRequest{
			PoolUID:          binding.PoolUID,
			WriterGeneration: lease.WriterGeneration,
			RequestID:        "claim-1",
		})
		if r.StatusCode == http.StatusOK {
			if err := json.NewDecoder(r.Body).Decode(&claimed); err != nil {
				_ = r.Body.Close()
				t.Fatal(err)
			}
			_ = r.Body.Close()
			break
		}
		_ = r.Body.Close()
		time.Sleep(50 * time.Millisecond)
	}
	if claimed.RoundID == "" {
		t.Fatal("timed out waiting for data-plane pending discovery refresh")
	}
	pushEndpoints("2", claimed.RoundID, []adminv1.Endpoint{
		{ID: "pod-a", Generation: "1", Address: podAURL, Selectable: true},
	})

	// Poll until data plane receives the snapshot + refresh ack and routes to Pod A.
	var lastStatus int
	var lastBody string
	waitConditionMsg(t, 5*time.Second, func() bool {
		r := chat(context.Background(), t, client, proc.dataURL, configuredAPIKey, false)
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		lastStatus = r.StatusCode
		lastBody = string(b)
		return r.StatusCode == http.StatusOK
	}, func() string { return fmt.Sprintf("status=%d body=%s", lastStatus, lastBody) })
	_ = lastStatus
	_ = lastBody
	if podA.ChatRequests.Load() < 1 || podB.ChatRequests.Load() != 0 {
		t.Fatalf("expected traffic only on podA, got a=%d b=%d", podA.ChatRequests.Load(), podB.ChatRequests.Load())
	}

	// 3. Hot-swap inventory to Pod B WITHOUT publishing a new release.
	beforePodA := podA.ChatRequests.Load()
	pushEndpoints("3", "", []adminv1.Endpoint{
		{ID: "pod-b", Generation: "1", Address: podBURL, Selectable: true},
	})
	waitCondition(t, 5*time.Second, func() bool {
		beforeB := podB.ChatRequests.Load()
		r := chat(context.Background(), t, client, proc.dataURL, configuredAPIKey, false)
		defer r.Body.Close()
		return r.StatusCode == http.StatusOK && podB.ChatRequests.Load() > beforeB
	})
	// Subsequent request must exclusively hit Pod B, not Pod A.
	snapA := podA.ChatRequests.Load()
	snapB := podB.ChatRequests.Load()
	r := chat(context.Background(), t, client, proc.dataURL, configuredAPIKey, false)
	_ = r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("request after hot swap status = %d, want 200", r.StatusCode)
	}
	if podA.ChatRequests.Load() != snapA || podB.ChatRequests.Load() != snapB+1 {
		t.Fatalf("expected only podB to serve after hot swap; before=(%d,%d) after=(%d,%d) initialA=%d",
			snapA, snapB, podA.ChatRequests.Load(), podB.ChatRequests.Load(), beforePodA)
	}

	// 4. Scale down to zero Ready pods -> data plane must fail closed with 503 and zero upstream calls.
	pushEndpoints("4", "", []adminv1.Endpoint{})
	waitCondition(t, 5*time.Second, func() bool {
		resp := chat(context.Background(), t, client, proc.dataURL, configuredAPIKey, false)
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	})
	zeroA, zeroB := podA.ChatRequests.Load(), podB.ChatRequests.Load()
	resp = chat(context.Background(), t, client, proc.dataURL, configuredAPIKey, false)
	defer resp.Body.Close()
	assertDiscoveryUnavailable(t, resp, "no_eligible_target")
	if podA.ChatRequests.Load() != zeroA || podB.ChatRequests.Load() != zeroB {
		t.Fatalf("scaled-to-zero request reached upstream: a=%d->%d b=%d->%d",
			zeroA, podA.ChatRequests.Load(), zeroB, podB.ChatRequests.Load())
	}
}

func assertDiscoveryUnavailable(t *testing.T, resp *http.Response, reason string) {
	t.Helper()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("discovery status = %d, want 503 (%s)", resp.StatusCode, reason)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["reason"] != reason {
		t.Fatalf("discovery error = %v, want reason %q", body, reason)
	}
}

func waitCondition(t *testing.T, timeout time.Duration, fn func() bool) {
	t.Helper()
	waitConditionMsg(t, timeout, fn, nil)
}

func waitConditionMsg(t *testing.T, timeout time.Duration, fn func() bool, msg func() string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	if msg != nil {
		t.Fatalf("condition not met before timeout: %s", msg())
	}
	t.Fatal("condition not met before timeout")
}
