package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
)

func TestAdminCallerKeysAndGlobalEntryAuth(t *testing.T) {
	st, err := sqlite.Open(t.TempDir() + "/admin-ck.db")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer func() { _ = st.Close(context.Background()) }()

	srv := New(st, nil)
	handler := srv.Handler()

	// 1. Create CallerKey via Admin API.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/admin/v1/namespaces/default/caller-keys/team-a",
		strings.NewReader(`{"subject":"team-a","description":"shared key"}`))
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT caller-key status = %d body = %s", rec.Code, rec.Body.String())
	}
	var created adminv1.CallerKeyWriteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if !strings.HasPrefix(created.Secret, "ib-key-") {
		t.Fatalf("expected generated secret, got %q", created.Secret)
	}

	// 2. GET /caller-keys/{name} never returns secret or hash.
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/namespaces/default/caller-keys/team-a", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET caller-key status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), created.Secret) || strings.Contains(rec.Body.String(), `"hash"`) {
		t.Fatalf("GET caller-key leaked secret/hash: %s", rec.Body.String())
	}

	// 3. Snapshot includes redacted callerKeys.
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/snapshot", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET snapshot status = %d", rec.Code)
	}
	var snap adminv1.Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(snap.Resources), `"callerKeys"`) || !strings.Contains(string(snap.Resources), `"team-a"`) {
		t.Fatalf("snapshot missing callerKeys: %s", snap.Resources)
	}
	if strings.Contains(string(snap.Resources), created.Secret) {
		t.Fatal("snapshot leaked raw caller key secret")
	}

	// 4. Entry with useGlobalKeys=true does not require inline callerKeys.
	entryBody := bytes.NewBufferString(`{
		"authMode":"public",
		"releaseGroup":"default",
		"listener":"data",
		"host":"*",
		"pathPrefix":"/",
		"matchMode":"by_model",
		"protocol":{"active":"openai-chat@builtin"},
		"primaryAuth":{"active":"api-key@builtin","config":{"header":"Authorization","useGlobalKeys":true}}
	}`)
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/admin/v1/namespaces/default/entries/chat", entryBody)
	req.Header.Set("Authorization", "Bearer test-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT global-auth entry status = %d body = %s", rec.Code, rec.Body.String())
	}

	// 5. Delete CallerKey requires matching If-Match.
	req = httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/admin/v1/namespaces/default/caller-keys/team-a", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("DELETE without If-Match status = %d, want 412", rec.Code)
	}

	req = httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/admin/v1/namespaces/default/caller-keys/team-a", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("If-Match", created.Meta.Revision)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE with If-Match status = %d, want 204", rec.Code)
	}
}
