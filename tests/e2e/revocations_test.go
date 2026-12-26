package e2e_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

func TestConfiguredGatewayHardRevocation(t *testing.T) {
	for _, dependency := range []string{"plugin", "credential", "inline-protocol"} {
		t.Run(dependency, func(t *testing.T) {
			final := mockopenai.NewBarrier()
			affected := mockopenai.New(mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "affected"}),
				mockopenai.WithFinalFrameBarrier(final))
			unrelated := mockopenai.New()
			affectedURL, unrelatedURL := startMock(t, affected), startMock(t, unrelated)
			t.Cleanup(final.Release)
			storePath := filepath.Join(t.TempDir(), "revocation.db")
			process := startConfiguredProcess(t, storePath)
			t.Cleanup(func() { process.stop(t) })
			client := &http.Client{Timeout: 5 * time.Second}
			adminBase := process.adminURL + "/admin/v1/namespaces/default"
			revisions := putConfiguredDeclarations(t, client, process.adminURL, affectedURL, affectedURL, unrelatedURL)
			revisions.route = putDeclaration(t, client, adminBase+"/entries/chat/routes/mock-gpt", revisions.route, adminv1.ModelRouteSpec{
				Model: "mock-gpt", OperationID: "openai.chat",
				Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}},
			})
			otherRoute := putDeclaration(t, client, adminBase+"/entries/chat/routes/unrelated", "", adminv1.ModelRouteSpec{
				Model: "unrelated", OperationID: "openai.chat",
				Targets: []adminv1.RouteTarget{{Pool: "pool-b", Weight: 100}},
			})
			extra := []adminv1.ResourceSelection{{Kind: "ModelRoute", Name: "unrelated", Revision: otherRoute}}
			// Pool A has the compiler's healthy mount; the single-endpoint pool B does not.
			kind, versionID := "plugin", "default/healthy@builtin-v1"
			poolProtocol := "openai-chat@builtin"
			credentialName := ""
			switch dependency {
			case "inline-protocol":
				versionID, poolProtocol = "default/openai-chat@local-v2", "openai-chat@local-v2"
				rev := putDeclaration(t, client, adminBase+"/plugins/openai-chat/versions/local-v2", "", adminv1.PluginVersionSpec{
					Category: "protocol", Carrier: "builtin", ImplementationID: "builtin/openai-chat/1",
					Stages: []string{"EncodeUpstream"},
				})
				extra = append(extra, adminv1.ResourceSelection{Kind: "PluginVersion", Name: poolProtocol, Revision: rev})
			case "credential":
				kind, credentialName = "credential", "affected"
				res := adminRequest(t, client, http.MethodPut, adminBase+"/credentials/affected", "",
					adminv1.CredentialWrite{Material: []byte("Bearer mock-upstream-token")})
				var credential adminv1.Credential
				err := json.NewDecoder(res.Body).Decode(&credential)
				_ = res.Body.Close()
				if err != nil || len(credential.Versions) != 1 {
					t.Fatalf("create credential: HTTP %d, %v", res.StatusCode, err)
				}
				versionID = "default/affected@" + credential.Versions[0].Version
				extra = append(extra, adminv1.ResourceSelection{Kind: "Credential", Name: "affected", Revision: credential.Meta.Revision})
			}
			if dependency != "plugin" {
				revisions.poolA = putDeclaration(t, client, adminBase+"/pools/pool-a", revisions.poolA, adminv1.BackendPoolSpec{
					Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: poolProtocol},
					CredentialRef: credentialName, UpstreamAuth: "none",
					Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
					StaticEndpoints: []adminv1.Endpoint{{
						ID: "a-healthy", Generation: "a-1", Address: affectedURL, Selectable: true,
					}},
				})
			}
			selected := append(selections(revisions), extra...)
			chosen := adminv1.ReleaseRequest{RequestID: "original", ReleaseGroup: "configured-e2e", Selections: selected}
			res := adminRequest(t, client, http.MethodPost, process.adminURL+"/admin/v1/releases", "", chosen)
			defer res.Body.Close()
			if res.StatusCode != http.StatusAccepted {
				checkRevocationHTTP(t, res, http.StatusAccepted, "")
			}
			var released adminv1.Release
			err := json.NewDecoder(res.Body).Decode(&released)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusAccepted || err != nil {
				t.Fatalf("publish: HTTP %d, %v", res.StatusCode, err)
			}
			waitAdmitted(t, client, process.adminURL, released.CandidateRevision)

			stream := beginStreamWithContext(t.Context(), t, client, process.dataURL, configuredAPIKey)
			t.Cleanup(func() { _ = stream.response.Body.Close() })
			stream.readUntil(t, "affected")
			req := adminv1.RevocationRequest{
				RequestID: "revoke", ReleaseGroup: "configured-e2e", Kind: kind, VersionID: versionID, CancelInFlight: true,
			}
			postAndCheckRevocationHTTP(t, client, process.adminURL+"/admin/v1/revocations", req, http.StatusAccepted, "")
			select {
			case observed := <-affected.Cancellations():
				if !observed.Cancelled {
					t.Fatal("upstream did not observe cancellation")
				}
			case <-time.After(4 * time.Second):
				t.Fatal("hard revocation did not cancel its in-flight upstream")
			}
			tail, readErr := io.ReadAll(stream.reader)
			_ = stream.response.Body.Close()
			if !errors.Is(readErr, io.ErrUnexpectedEOF) || strings.Contains(string(tail), "[DONE]") || affected.ChatRequests.Load() != 1 {
				t.Fatalf("revoked stream tail=%q err=%v calls=%d", tail, readErr, affected.ChatRequests.Load())
			}
			checkServing := func() {
				t.Helper()
				request := chat(t.Context(), t, client, process.dataURL, configuredAPIKey, false)
				defer request.Body.Close()
				checkRevocationHTTP(t, request, http.StatusServiceUnavailable, "")
				if affected.ChatRequests.Load() != 1 {
					t.Fatalf("revoked work reached the upstream; call count = %d", affected.ChatRequests.Load())
				}
				before := unrelated.ChatRequests.Load()
				other, err := http.NewRequestWithContext(t.Context(), http.MethodPost, process.dataURL+"/v1/chat/completions",
					strings.NewReader(`{"model":"unrelated","messages":[{"role":"user","content":"test"}]}`))
				if err != nil {
					t.Fatal(err)
				}
				other.Host = configuredHost
				other.Header.Set("Authorization", "Bearer "+configuredAPIKey)
				other.Header.Set("Content-Type", "application/json")
				response, err := client.Do(other)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				checkRevocationHTTP(t, response, http.StatusOK, "")
				if unrelated.ChatRequests.Load() != before+1 {
					t.Fatal("unrelated request did not reach its upstream")
				}
			}
			checkServing()
			process.stop(t)
			process = startConfiguredProcess(t, storePath)
			waitAdmitted(t, client, process.adminURL, released.CandidateRevision)
			checkServing()

			chosen.RequestID, chosen.BaseRevision = "reissue", released.CandidateRevision
			preview := adminv1.PreviewRequest{ReleaseGroup: chosen.ReleaseGroup, BaseRevision: chosen.BaseRevision, Selections: selected}
			postAndCheckRevocationHTTP(t, client, process.adminURL+"/admin/v1/releases/preview", preview, http.StatusUnprocessableEntity, versionID)
			postAndCheckRevocationHTTP(t, client, process.adminURL+"/admin/v1/releases", chosen, http.StatusUnprocessableEntity, versionID)
			waitAdmitted(t, client, process.adminURL, released.CandidateRevision)
		})
	}
}

func TestConfiguredGatewayHardRevocationBeforeResponseCommit(t *testing.T) {
	first := mockopenai.NewBarrier()
	upstream := mockopenai.New(mockopenai.WithFirstFrameBarrier(first))
	upstreamURL := startMock(t, upstream)
	t.Cleanup(first.Release)
	process := startConfiguredProcess(t, filepath.Join(t.TempDir(), "precommit-revocation.db"))
	t.Cleanup(func() { process.stop(t) })
	client := &http.Client{Timeout: 8 * time.Second}
	revisions := putConfiguredDeclarations(t, client, process.adminURL, upstreamURL, upstreamURL, upstreamURL)
	res := adminRequest(t, client, http.MethodPost, process.adminURL+"/admin/v1/releases", "", adminv1.ReleaseRequest{
		RequestID: "original", ReleaseGroup: "configured-e2e", Selections: selections(revisions),
	})
	defer res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		checkRevocationHTTP(t, res, http.StatusAccepted, "")
	}
	var released adminv1.Release
	if err := json.NewDecoder(res.Body).Decode(&released); err != nil {
		t.Fatal(err)
	}
	waitAdmitted(t, client, process.adminURL, released.CandidateRevision)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, process.dataURL+"/v1/chat/completions",
		strings.NewReader(`{"model":"mock-gpt","stream":true,"messages":[{"role":"user","content":"test"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Host = configuredHost
	request.Header.Set("Authorization", "Bearer "+configuredAPIKey)
	request.Header.Set("Content-Type", "application/json")
	type requestResult struct {
		response *http.Response
		err      error
	}
	result := make(chan requestResult)
	go func() {
		response, err := client.Do(request)
		select {
		case result <- requestResult{response: response, err: err}:
		case <-request.Context().Done():
			if response != nil {
				_ = response.Body.Close()
			}
		}
	}()
	select {
	case <-first.Reached():
	case got := <-result:
		if got.response != nil {
			_ = got.response.Body.Close()
		}
		t.Fatalf("gateway responded before the blocked first frame: %+v", got)
	case <-time.After(4 * time.Second):
		t.Fatal("upstream did not reach the first-frame barrier")
	}
	postAndCheckRevocationHTTP(t, client, process.adminURL+"/admin/v1/revocations", adminv1.RevocationRequest{
		RequestID: "revoke-before-commit", ReleaseGroup: "configured-e2e", Kind: "plugin",
		VersionID: "default/healthy@builtin-v1", CancelInFlight: true,
	}, http.StatusAccepted, "")
	select {
	case got := <-result:
		if got.err != nil {
			t.Fatal(got.err)
		}
		defer got.response.Body.Close()
		checkRevocationHTTP(t, got.response, http.StatusServiceUnavailable, `"error":"version_revoked"`)
	case <-time.After(4 * time.Second):
		t.Fatal("gateway did not complete the revoked request")
	}
	select {
	case observed := <-upstream.Cancellations():
		if !observed.Cancelled {
			t.Fatal("upstream did not observe cancellation")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("upstream did not report cancellation")
	}
	if got := upstream.ChatRequests.Load(); got != 1 {
		t.Fatalf("upstream calls = %d, want one", got)
	}
}

func postAndCheckRevocationHTTP(t *testing.T, client *http.Client, target string, value any, status int, contains string) {
	t.Helper()
	res := adminRequest(t, client, http.MethodPost, target, "", value)
	defer res.Body.Close()
	if status == http.StatusUnprocessableEntity {
		body, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status || strings.Contains(string(body), contains) || !strings.Contains(string(body), "dependency_unsatisfied") || !strings.Contains(string(body), "dependency_revoked") {
			t.Fatalf("unsafe rejection %d: %s", res.StatusCode, body)
		}
		return
	}
	checkRevocationHTTP(t, res, status, contains)
}

func checkRevocationHTTP(t *testing.T, res *http.Response, status int, contains string) {
	t.Helper()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status || !strings.Contains(string(body), contains) {
		t.Fatalf("HTTP %d, want %d with %q, read error %v, body %s", res.StatusCode, status, contains, err, body)
	}
}
