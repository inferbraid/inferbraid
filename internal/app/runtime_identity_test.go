package app

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inferbraid/inferbraid/internal/testutil"
)

func TestStrictRuntimePeerIdentity(t *testing.T) {
	t.Parallel()
	certs := testutil.NewTestCertificates(t)
	runtime := &controlPlaneRuntime{group: "group-a", strictPeers: true}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _, ok := runtime.authenticateRuntime(w, r)
		if ok {
			if id.InstanceID != "dp-a" || id.ReleaseGroup != "group-a" {
				t.Errorf("unexpected authenticated identity: %+v", id)
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	server.TLS = certs.ServerTLSConfig()
	server.StartTLS()
	t.Cleanup(server.Close)
	for _, tt := range []struct {
		name       string
		uris       []string
		claimedID  string
		claimedGrp string
		want       int
	}{
		{"valid", []string{"spiffe://inferbraid.com/dp/group-a/dp-a"}, "dp-a", "group-a", http.StatusNoContent},
		{"different instance", []string{"spiffe://inferbraid.com/dp/group-a/dp-b"}, "dp-a", "group-a", http.StatusForbidden},
		{"different group", []string{"spiffe://inferbraid.com/dp/group-b/dp-a"}, "dp-a", "group-a", http.StatusForbidden},
		{"unserved group", []string{"spiffe://inferbraid.com/dp/group-b/dp-a"}, "dp-a", "group-b", http.StatusForbidden},
		{"admin role", []string{"spiffe://inferbraid.com/admin"}, "dp-a", "group-a", http.StatusForbidden},
		{"operator role", []string{"spiffe://inferbraid.com/operator"}, "dp-a", "group-a", http.StatusForbidden},
		{"legacy certificate", nil, "dp-a", "group-a", http.StatusForbidden},
		{"ambiguous certificate", []string{"spiffe://inferbraid.com/dp/group-a/dp-a", "spiffe://inferbraid.com/operator"}, "dp-a", "group-a", http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-InferBraid-Service-ID", tt.claimedID)
			req.Header.Set("X-InferBraid-Release-Group", tt.claimedGrp)
			peerStatus(t, certs.ClientTLSConfigWithURIs(t, tt.uris...), req, tt.want)
		})
	}
}

func TestStrictSplitManagementPeerRoles(t *testing.T) {
	t.Parallel()
	const operatorToken = "fixture-operator-token"
	certs := testutil.NewTestCertificates(t)
	server := httptest.NewUnstartedServer(splitAdminPeerHandler(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }), operatorToken,
	))
	server.TLS = certs.ServerTLSConfig()
	server.StartTLS()
	t.Cleanup(server.Close)
	for _, tt := range []struct {
		role, path, token string
		want              int
	}{
		{"admin", "/admin/v1/status", "fixture-admin-token", http.StatusNoContent},
		{"operator", "/admin/v1/status", operatorToken, http.StatusNoContent},
		{"operator", "/admin/v1/status", "fixture-admin-token", http.StatusForbidden},
		{"admin", "/admin/v1/status", operatorToken, http.StatusForbidden},
		{"probe", "/readyz", "", http.StatusNoContent},
		{"probe", "/admin/v1/status", "fixture-admin-token", http.StatusForbidden},
		{"dp/group-a/dp-a", "/admin/v1/status", "fixture-admin-token", http.StatusForbidden},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+tt.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if tt.token != "" {
			req.Header.Set("Authorization", "Bearer "+tt.token)
		}
		peerStatus(t, certs.ClientTLSConfigWithURIs(t, "spiffe://inferbraid.com/"+tt.role), req, tt.want)
	}
}

func TestStrictDataPlaneCertificateConfiguration(t *testing.T) {
	t.Parallel()
	certs := testutil.NewTestCertificates(t)
	certPath, keyPath := certs.ClientFilesWithURI(t, "spiffe://inferbraid.com/dp/group-a/dp-a")
	base := ServeOptions{
		Mode: "dp", Production: true, ServiceID: "dp-a", ReleaseGroup: "group-a",
		TLSCertFile: certPath, TLSKeyFile: keyPath, TLSCAFile: certs.CAPath,
		ControlURL: "https://control.example.test",
	}
	for _, tt := range []struct {
		name        string
		change      func(*ServeOptions)
		wantSuccess bool
	}{
		{"matching identity", func(*ServeOptions) {}, true},
		{"different service", func(opt *ServeOptions) { opt.ServiceID = "dp-b" }, false},
		{"different release group", func(opt *ServeOptions) { opt.ReleaseGroup = "group-b" }, false},
		{"legacy certificate in production", func(opt *ServeOptions) {
			opt.TLSCertFile, opt.TLSKeyFile = certs.ClientCertPath, certs.ClientKeyPath
		}, false},
		{"legacy certificate in development", func(opt *ServeOptions) {
			opt.Production = false
			opt.TLSCertFile, opt.TLSKeyFile = certs.ClientCertPath, certs.ClientKeyPath
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opt := base
			tt.change(&opt)
			if err := validateSplitOptions(opt, false); (err == nil) != tt.wantSuccess {
				t.Fatalf("validation = %v, want success: %t", err, tt.wantSuccess)
			}
		})
	}
}

func peerStatus(t *testing.T, cfg *tls.Config, req *http.Request, want int) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	defer client.CloseIdleConnections()
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		t.Fatalf("%s status = %d, want %d", req.URL.Path, response.StatusCode, want)
	}
}
