package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

type fakeCredentialService struct {
	namespace, name, version string
}

func (f fakeCredentialService) PutCredential(
	context.Context, string, string, string, adminv1.CredentialWrite,
) (adminv1.Credential, error) {
	return adminv1.Credential{}, nil
}

func (f fakeCredentialService) GetCredential(_ context.Context, namespace, name string) (adminv1.Credential, error) {
	if namespace != f.namespace || name != f.name {
		return adminv1.Credential{}, context.Canceled
	}
	return adminv1.Credential{
		Meta:     adminv1.ResourceMeta{Namespace: namespace, Name: name},
		Versions: []adminv1.CredentialVersion{{Version: f.version, Status: "active"}},
	}, nil
}

func (f fakeCredentialService) DeleteCredential(context.Context, string, string, string) error {
	return nil
}

type fakeOpenedCredential struct {
	material  string
	destroyed *atomic.Int64
}

func (f *fakeOpenedCredential) Material() []byte { return []byte(f.material) }
func (f *fakeOpenedCredential) Destroy()         { f.destroyed.Add(1) }

type fakeVersionOpener struct {
	opened *fakeOpenedCredential
}

func (f fakeVersionOpener) OpenVersion(context.Context, string) (admin.OpenedCredential, error) {
	return f.opened, nil
}

func newProbeAdmin(t *testing.T, allowLoopback bool) *admin.Server {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "probe.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	srv := admin.New(st, registry.New())
	srv.ProbeHTTP = transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: 5 * time.Second, AllowLoopback: allowLoopback,
	})
	return srv
}

func probeRequest(t *testing.T, srv *admin.Server, request adminv1.ProbeUpstreamRequest) adminv1.ProbeUpstreamResponse {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/admin/v1/namespaces/default/diagnostics/probe-upstream", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	var response adminv1.ProbeUpstreamResponse
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	return response
}

func TestProbeRejectsSSRFAndExternalPlainHTTP(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name          string
		allowLoopback bool
		kind          string
		endpoint      string
		wantError     string
	}{
		{"ssrf loopback denied", false, "self_hosted", "http://127.0.0.1:9", "target_address_denied"},
		{"external requires https", true, "external", "", "target_address_denied"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := newProbeAdmin(t, tt.allowLoopback)
			endpoint := tt.endpoint
			if endpoint == "" {
				upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					t.Error("plain HTTP external probe reached the upstream")
				}))
				defer upstream.Close()
				endpoint = upstream.URL
			}
			response := probeRequest(t, srv, adminv1.ProbeUpstreamRequest{
				Kind: tt.kind, Endpoint: endpoint, TimeoutMs: 500,
			})
			if response.OK || response.ErrorCode != tt.wantError || response.ProbeOrigin != "control-plane" {
				t.Fatalf("response = %#v", response)
			}
		})
	}
}

func TestProbeDestroysCredentialAndNeverEchoesPlaintext(t *testing.T) {
	t.Parallel()
	const material = "Bearer sk-plaintext-secret"
	const headerMarker = "x-header-plaintext-placeholder"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != material {
			t.Errorf("Authorization = %q, want delivered credential material", got)
		}
		w.Header().Set("X-Upstream-Secret", headerMarker)
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"` + material + `"},{"id":"` + headerMarker + `"}]}`))
	}))
	defer upstream.Close()
	srv := newProbeAdmin(t, true)
	opened := &fakeOpenedCredential{material: material, destroyed: &atomic.Int64{}}
	srv.Credentials = fakeCredentialService{namespace: "default", name: "key", version: "v1"}
	srv.CredentialVersions = fakeVersionOpener{opened: opened}
	response := probeRequest(t, srv, adminv1.ProbeUpstreamRequest{
		Kind: "self_hosted", Endpoint: upstream.URL, CredentialRef: "key", TimeoutMs: 1000,
	})
	if !response.OK || response.ModelCount != 1 || len(response.Models) != 1 || response.Models[0] != "gpt-4o" {
		t.Fatalf("response = %#v", response)
	}
	if opened.destroyed.Load() != 1 {
		t.Fatalf("credential Destroy calls = %d, want 1", opened.destroyed.Load())
	}
	encoded, _ := json.Marshal(response)
	for _, secret := range []string{material, "sk-plaintext-secret", headerMarker} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("probe response echoed plaintext: %s", encoded)
		}
	}
}

func TestProbeBodyLimitAndTimeout(t *testing.T) {
	t.Parallel()
	oversized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("a"), 2<<20+4096))
	}))
	defer oversized.Close()
	srv := newProbeAdmin(t, true)
	response := probeRequest(t, srv, adminv1.ProbeUpstreamRequest{
		Kind: "self_hosted", Endpoint: oversized.URL, TimeoutMs: 5000,
	})
	if !response.Truncated || response.ModelCount != 0 || !response.OK {
		t.Fatalf("oversized response = %#v", response)
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(900 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer slow.Close()
	timedOut := probeRequest(t, srv, adminv1.ProbeUpstreamRequest{
		Kind: "self_hosted", Endpoint: slow.URL, TimeoutMs: 500,
	})
	if timedOut.OK || timedOut.ErrorCode != "control_plane_network_unreachable" ||
		!strings.Contains(timedOut.Message, "timed out") {
		t.Fatalf("timeout response = %#v", timedOut)
	}
}

func TestProbeRequiresDiagnosticsProbeAndCredentialScope(t *testing.T) {
	t.Parallel()
	srv := newProbeAdmin(t, true)
	opened := &fakeOpenedCredential{material: "Bearer secret", destroyed: &atomic.Int64{}}
	srv.Credentials = fakeCredentialService{namespace: "default", name: "key", version: "v1"}
	srv.CredentialVersions = fakeVersionOpener{opened: opened}
	srv.Tokens["telemetry-only"] = admin.TokenGrant{
		Subject: "reader", Permissions: map[string]bool{adminv1.PermissionTelemetryRead: true},
	}
	srv.Tokens["probe-only"] = admin.TokenGrant{
		Subject: "prober", Permissions: map[string]bool{adminv1.PermissionDiagnosticsProbe: true},
	}
	call := func(token string, withCredential bool) int {
		request := adminv1.ProbeUpstreamRequest{Kind: "self_hosted", Endpoint: "https://127.0.0.1:9"}
		if withCredential {
			request.CredentialRef = "key"
		}
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
			"/admin/v1/namespaces/default/diagnostics/probe-upstream", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		srv.Handler().ServeHTTP(res, req)
		return res.Code
	}
	if got := call("telemetry-only", false); got != http.StatusForbidden {
		t.Fatalf("missing diagnostics permission status = %d", got)
	}
	if got := call("probe-only", true); got != http.StatusForbidden {
		t.Fatalf("missing credential scope status = %d", got)
	}
	if opened.destroyed.Load() != 0 {
		t.Fatal("credential was opened for a denied probe")
	}
}
