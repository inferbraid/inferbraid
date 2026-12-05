package e2e_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
)

func TestDashboardCreateDraftsAndPublish(t *testing.T) {
	const material = "Bearer fake-dashboard-upstream"
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.Header.Get("Authorization") != material {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"dashboard-upstream"}`)
	}))
	t.Cleanup(upstream.Close)

	process := startConfiguredProcess(t, filepath.Join(t.TempDir(), "dashboard-create.db"))
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}
	namespace := process.adminURL + "/admin/v1/namespaces/default"
	credentialPath := namespace + "/credentials/new-key"
	encoded := base64.StdEncoding.EncodeToString([]byte(material))
	// Match the Dashboard's format: byte string, not an inline key in the pool.
	credential := putDeclaration(t, client, credentialPath, "", map[string]string{"material": encoded})
	entry := putDeclaration(t, client, namespace+"/entries/new-entry", "", struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{
		EntrySpec: adminv1.EntrySpec{
			ReleaseGroup: "configured-e2e", Listener: "data", Host: configuredHost, PathPrefix: "/",
			MatchMode: "by_model", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		},
		AuthMode: "trusted",
	})
	pool := putDeclaration(t, client, namespace+"/pools/new-pool", "", adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		CredentialRef: "new-key", UpstreamAuth: "credential",
		Capabilities: map[string]string{"operation": "openai.chat"},
		StaticEndpoints: []adminv1.Endpoint{
			{ID: "primary", Generation: "1", Address: upstream.URL, Selectable: true},
		},
	})
	route := putDeclaration(t, client, namespace+"/entries/new-entry/routes/new-route", "", adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat", Targets: []adminv1.RouteTarget{{Pool: "new-pool", Weight: 100}},
	})

	duplicate := adminRequest(t, client, http.MethodPut, credentialPath, "", map[string]string{
		"material": base64.StdEncoding.EncodeToString([]byte("Bearer fake-duplicate")),
	})
	_ = duplicate.Body.Close()
	if duplicate.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("duplicate credential status = %d, want 412", duplicate.StatusCode)
	}
	snapshot := adminRequest(t, client, http.MethodGet, process.adminURL+"/admin/v1/snapshot", "", nil)
	body, err := io.ReadAll(snapshot.Body)
	_ = snapshot.Body.Close()
	if err != nil || snapshot.StatusCode != http.StatusOK {
		t.Fatalf("read snapshot: status=%d err=%v", snapshot.StatusCode, err)
	}
	if bytes.Contains(body, []byte(material)) || bytes.Contains(body, []byte(encoded)) {
		t.Fatal("snapshot exposed credential material")
	}
	if state := readDashboardGroup(t, client, process.adminURL); state.DesiredRevision != "" || state.Converged {
		t.Fatal("saving drafts activated a release")
	}
	unpublished := chat(t.Context(), t, client, process.dataURL, "fake-caller", false)
	_ = unpublished.Body.Close()
	if unpublished.StatusCode == http.StatusOK || upstreamCalls.Load() != 0 {
		t.Fatal("an unpublished route reached the upstream")
	}

	selected := []adminv1.ResourceSelection{
		{Namespace: "default", Kind: "credential", Name: "new-key", Revision: credential},
		{Namespace: "default", Kind: "entry", Name: "new-entry", Revision: entry},
		{Namespace: "default", Kind: "pool", Name: "new-pool", Revision: pool},
		{Namespace: "default", Kind: "route", Name: "new-route", Revision: route},
	}
	preview := adminv1.PreviewRequest{ReleaseGroup: "configured-e2e", Selections: selected}
	var plan adminv1.PreviewResponse
	jsonDashboardAdmin(t, client, process.adminURL+"/admin/v1/releases/preview", preview, http.StatusOK, &plan)
	if upstreamCalls.Load() != 0 {
		t.Fatal("preview reached the upstream")
	}
	var published adminv1.Release
	jsonDashboardAdmin(t, client, process.adminURL+"/admin/v1/releases", adminv1.ReleaseRequest{
		RequestID: "dashboard-create", ReleaseGroup: preview.ReleaseGroup, Selections: selected,
	}, http.StatusAccepted, &published)
	waitAdmitted(t, client, process.adminURL, published.CandidateRevision)

	response := chat(t.Context(), t, client, process.dataURL, "fake-caller", false)
	defer response.Body.Close()
	body, err = io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var result struct{ Model string }
	if err := json.Unmarshal(body, &result); err != nil ||
		response.StatusCode != http.StatusOK || result.Model != "dashboard-upstream" || upstreamCalls.Load() != 1 {
		t.Fatalf("infer with created resources: status=%d calls=%d err=%v body=%s",
			response.StatusCode, upstreamCalls.Load(), err, body)
	}
}
