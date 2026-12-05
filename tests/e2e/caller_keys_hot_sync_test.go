package e2e_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestCallerKeysHotSyncE2E(t *testing.T) {
	upstream := mockopenai.New(mockopenai.WithInstanceID("hot-key-pool"))
	upstreamURL := startMock(t, upstream)

	storePath := filepath.Join(t.TempDir(), "hot-keys.db")
	proc := startConfiguredProcess(t, storePath)
	t.Cleanup(func() { proc.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}

	// Declare Pool, Entry (useGlobalKeys=true, no inline keys), Route and publish once.
	credMeta := putResource(t, client, proc.adminURL+"/admin/v1/namespaces/default/credentials/up-cred", map[string]any{
		"material": []byte("Bearer upstream-secret"),
	})
	poolMeta := putResource(t, client, proc.adminURL+"/admin/v1/namespaces/default/pools/main-pool", map[string]any{
		"kind":          "self_hosted",
		"protocol":      map[string]any{"active": "openai-chat@builtin"},
		"credentialRef": "up-cred",
		"capabilities":  map[string]string{"operation": "openai.chat", "streaming": "true"},
		"staticEndpoints": []map[string]any{{
			"id": "ep-1", "generation": "gen-1", "address": upstreamURL, "selectable": true,
		}},
		"l2Pipeline": map[string]any{
			"filter": []map[string]any{{"active": "healthy@builtin"}},
		},
	})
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
			"config": map[string]any{"header": "Authorization", "useGlobalKeys": true},
		},
	})
	routeMeta := putResource(t, client, proc.adminURL+"/admin/v1/namespaces/default/entries/chat/routes/chat-route", map[string]any{
		"model":       "mock-gpt",
		"operationId": "openai.chat",
		"targets":     []map[string]any{{"pool": "main-pool", "weight": 100}},
		"l1Pipeline": map[string]any{
			"select": []map[string]any{{
				"active": "weighted@builtin",
				"config": map[string]any{"weights": map[string]int{"main-pool": 100}},
			}},
		},
	})

	selections := []adminv1.ResourceSelection{
		{Namespace: "default", Kind: "Credential", Name: "up-cred", Revision: credMeta.Revision},
		{Namespace: "default", Kind: "BackendPool", Name: "main-pool", Revision: poolMeta.Revision},
		{Namespace: "default", Kind: "Entry", Name: "chat", Revision: entryMeta.Revision},
		{Namespace: "default", Kind: "ModelRoute", Name: "chat-route", Revision: routeMeta.Revision},
	}
	preview := callerKeyAdminReq(t, client, http.MethodPost, proc.adminURL+"/admin/v1/releases/preview", "", map[string]any{
		"releaseGroup": "configured-e2e",
		"selections":   selections,
	})
	if preview.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(preview.Body)
		t.Fatalf("preview status = %d body = %s", preview.StatusCode, body)
	}
	_ = preview.Body.Close()
	relResp := callerKeyAdminReq(t, client, http.MethodPost, proc.adminURL+"/admin/v1/releases", "", map[string]any{
		"requestId":    "hot-sync-init",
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

	// 1. Before creating any CallerKey, requests are rejected with 401 and zero upstream calls.
	resp := chat(context.Background(), t, client, proc.dataURL, "non-existent", false)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", resp.StatusCode)
	}
	if upstream.ChatRequests.Load() != 0 {
		t.Fatalf("expected 0 upstream calls on 401, got %d", upstream.ChatRequests.Load())
	}

	// 2. Create CallerKey without publishing a new release -> works immediately.
	putKey := func(ifMatch string, body map[string]any) adminv1.CallerKeyWriteResponse {
		t.Helper()
		res := callerKeyAdminReq(t, client, http.MethodPut, proc.adminURL+"/admin/v1/namespaces/default/caller-keys/team-a", ifMatch, body)
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(res.Body)
			t.Fatalf("PUT caller-key status = %d body = %s", res.StatusCode, raw)
		}
		var out adminv1.CallerKeyWriteResponse
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	created := putKey("", map[string]any{"subject": "team-a-app"})
	if !strings.HasPrefix(created.Secret, "ib-key-") {
		t.Fatalf("expected generated key, got %q", created.Secret)
	}
	resp = chat(context.Background(), t, client, proc.dataURL, created.Secret, false)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("hot-synced key status = %d, want 200", resp.StatusCode)
	}
	if upstream.ChatRequests.Load() != 1 {
		t.Fatalf("expected 1 upstream call, got %d", upstream.ChatRequests.Load())
	}

	// 3. Restrict allowedModels without publishing -> mock-gpt is hidden (404) immediately.
	restricted := putKey(created.Meta.Revision, map[string]any{
		"subject":       "team-a-app",
		"allowedModels": []string{"other-model"},
	})
	resp = chat(context.Background(), t, client, proc.dataURL, created.Secret, false)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("model-restricted status = %d, want 404", resp.StatusCode)
	}
	if upstream.ChatRequests.Load() != 1 {
		t.Fatalf("model-restricted request reached upstream: %d", upstream.ChatRequests.Load())
	}

	// 4. Disable key without publishing -> 401 immediately.
	disabled := putKey(restricted.Meta.Revision, map[string]any{
		"subject": "team-a-app",
		"enabled": false,
	})
	resp = chat(context.Background(), t, client, proc.dataURL, created.Secret, false)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled key status = %d, want 401", resp.StatusCode)
	}

	// 5. Re-enable and rotate without publishing. The new secret retains
	// the model restriction and neither response reaches upstream.
	rotated := putKey(disabled.Meta.Revision, map[string]any{
		"enabled": true,
		"rotate":  true,
	})
	if rotated.Secret == "" || rotated.Secret == created.Secret {
		t.Fatalf("expected fresh rotated secret, got %q", rotated.Secret)
	}
	resp = chat(context.Background(), t, client, proc.dataURL, created.Secret, false)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old rotated secret status = %d, want 401", resp.StatusCode)
	}
	resp = chat(context.Background(), t, client, proc.dataURL, rotated.Secret, false)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || upstream.ChatRequests.Load() != 1 {
		t.Fatalf("rotation must preserve model authorization: status=%d upstream calls=%d",
			resp.StatusCode, upstream.ChatRequests.Load())
	}

	// 6. Only an explicit clear of the model restriction allows the route.
	cleared := putKey(rotated.Meta.Revision, map[string]any{"allowedModels": nil})
	resp = chat(context.Background(), t, client, proc.dataURL, rotated.Secret, false)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status after explicit scope clear = %d, want 200", resp.StatusCode)
	}

	// 7. Delete key without publishing -> 401 immediately.
	delResp := callerKeyAdminReq(t, client, http.MethodDelete, proc.adminURL+"/admin/v1/namespaces/default/caller-keys/team-a", cleared.Meta.Revision, nil)
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete caller-key status = %d, want 204", delResp.StatusCode)
	}
	resp = chat(context.Background(), t, client, proc.dataURL, rotated.Secret, false)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("deleted key status = %d, want 401", resp.StatusCode)
	}
}

func putResource(t *testing.T, client *http.Client, endpoint string, body map[string]any) adminv1.ResourceMeta {
	t.Helper()
	res := callerKeyAdminReq(t, client, http.MethodPut, endpoint, "", body)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("PUT %s status = %d body = %s", endpoint, res.StatusCode, raw)
	}
	var envelope struct {
		Meta adminv1.ResourceMeta `json:"meta"`
	}
	if err := json.NewDecoder(res.Body).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Meta
}

func callerKeyAdminReq(t *testing.T, client *http.Client, method, endpoint, ifMatch string, body any) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(context.Background(), method, endpoint, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+configuredAdminToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}
