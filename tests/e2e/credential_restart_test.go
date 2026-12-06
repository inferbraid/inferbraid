package e2e_test

import (
	"context"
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

func TestConfiguredGatewayUsesStoredCredentialAfterRestart(t *testing.T) {
	const material = "Bearer fake-credential-restart"
	var received atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != material {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		received.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"credential-mock"}`)
	}))
	t.Cleanup(upstream.Close)

	dbPath := filepath.Join(t.TempDir(), "credentials.db")
	first := startConfiguredProcess(t, dbPath)
	t.Cleanup(func() { first.stop(t) })
	client := &http.Client{Timeout: 5 * time.Second}
	revisions := putConfiguredDeclarations(t, client, first.adminURL, upstream.URL, upstream.URL, upstream.URL)
	const credentialName = "mock-upstream"
	credentialRevision := putDeclaration(t, client, first.adminURL+"/admin/v1/namespaces/default/credentials/"+credentialName,
		"", adminv1.CredentialWrite{Material: []byte(material)})
	revisions.poolA = putDeclaration(t, client, first.adminURL+"/admin/v1/namespaces/default/pools/pool-a",
		revisions.poolA, adminv1.BackendPoolSpec{
			Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
			UpstreamModel: "credential-mock", CredentialRef: credentialName,
			Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
			StaticEndpoints: []adminv1.Endpoint{
				{ID: "credential-mock", Generation: "one", Address: upstream.URL, Selectable: true},
			},
		})
	response := adminRequest(t, client, http.MethodPost, first.adminURL+"/admin/v1/releases", "", adminv1.ReleaseRequest{
		RequestID: "credential-restart", ReleaseGroup: "configured-e2e",
		Selections: append(selections(revisions), adminv1.ResourceSelection{
			Namespace: "default", Kind: "Credential", Name: credentialName, Revision: credentialRevision,
		}),
	})
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusAccepted {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("release status = %d, body = %s", response.StatusCode, body)
	}
	var release adminv1.Release
	if err := json.NewDecoder(response.Body).Decode(&release); err != nil {
		t.Fatal(err)
	}
	waitAdmitted(t, client, first.adminURL, release.CandidateRevision)
	assertCredentialUpstream(t, client, first.dataURL)
	first.stop(t)

	second := startConfiguredProcess(t, dbPath)
	t.Cleanup(func() { second.stop(t) })
	waitAdmitted(t, client, second.adminURL, release.CandidateRevision)
	assertCredentialUpstream(t, client, second.dataURL)
	if got := received.Load(); got != 2 {
		t.Fatalf("upstream requests with correct credential = %d, want 2", got)
	}
}

func assertCredentialUpstream(t *testing.T, client *http.Client, target string) {
	t.Helper()
	response := chat(context.Background(), t, client, target, configuredAPIKey, false)
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || string(body) != `{"model":"credential-mock"}` {
		t.Fatalf("upstream response status = %d, body = %s", response.StatusCode, body)
	}
}
