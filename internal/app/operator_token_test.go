package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/internal/testutil"
)

func TestOperatorTokenOnAdminListeners(t *testing.T) {
	const adminToken, operatorToken = "fixture-admin-token", "fixture-operator-token"
	for _, mode := range []string{"merged", "cp"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			writeFile := func(name string, value []byte) string {
				t.Helper()
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, value, 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			// Hold both listeners until startup to obtain distinct addresses.
			var netConfig net.ListenConfig
			listener, err := netConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			other, err := netConfig.Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				_ = listener.Close()
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close(); _ = other.Close() })
			opt := ServeOptions{
				Mode: mode, ServiceID: mode + "-fixture", Production: true,
				StoreDSN: "sqlite://" + filepath.Join(dir, "test.db"),
				Listen:   other.Addr().String(), AdminListen: listener.Addr().String(), ControlListen: other.Addr().String(),
				AdminTokenFile:    writeFile("admin.token", []byte(adminToken)),
				OperatorTokenFile: writeFile("operator.token", []byte(" "+operatorToken+"\n")),
				DisableDashboard:  true,
			}
			client := &http.Client{Timeout: time.Second}
			defer client.CloseIdleConnections()
			operatorClient := client
			endpoint := "http://" + opt.AdminListen
			var certs *testutil.TestCertificates
			if mode == "cp" {
				certs = testutil.NewTestCertificates(t)
				opt.TLSCertFile, opt.TLSKeyFile, opt.TLSCAFile = certs.CertPath, certs.KeyPath, certs.CAPath
				opt.WrappingKeyFile = writeFile("wrapping.key", bytes.Repeat([]byte{1}, 32))
				client.Transport = &http.Transport{TLSClientConfig: certs.ClientTLSConfigWithURIs(t, "spiffe://inferbraid.com/admin")}
				operatorClient = &http.Client{Timeout: time.Second, Transport: &http.Transport{
					TLSClientConfig: certs.ClientTLSConfigWithURIs(t, "spiffe://inferbraid.com/operator"),
				}}
				defer operatorClient.CloseIdleConnections()
				endpoint = "https://" + opt.AdminListen
			}
			_ = listener.Close()
			_ = other.Close()

			ctx, stop := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- Serve(ctx, opt) }()
			t.Cleanup(func() {
				stop()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})

			send := func(method, path, token, body string, headers map[string]string) (*http.Response, error) {
				req, err := http.NewRequestWithContext(ctx, method, endpoint+path, strings.NewReader(body))
				if err != nil {
					return nil, err
				}
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				for key, value := range headers {
					req.Header.Set(key, value)
				}
				if token == operatorToken {
					return operatorClient.Do(req)
				}
				return client.Do(req)
			}
			for deadline := time.Now().Add(5 * time.Second); ; {
				resp, err := send(http.MethodGet, "/readyz", "", "", nil)
				if err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						break
					}
				}
				if time.Now().After(deadline) {
					t.Fatalf("Admin listener not ready: response=%v error=%v", resp, err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if mode == "cp" {
				probe := certs.ClientTLSConfigWithURIs(t, "spiffe://inferbraid.com/probe")
				probe.ServerName = "" // Probe URLs verify the loopback IP SAN.
				for _, path := range []string{
					endpoint + "/readyz", "https://" + opt.ControlListen + "/healthz",
				} {
					req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
					if err != nil {
						t.Fatal(err)
					}
					peerStatus(t, probe, req, http.StatusOK)
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/admin/v1/status", nil)
				if err != nil {
					t.Fatal(err)
				}
				peerStatus(t, probe, req, http.StatusForbidden)
			}
			check := func(method, path, token, body string, headers map[string]string, status int) ([]byte, []*http.Cookie) {
				t.Helper()
				resp, err := send(method, path, token, body, headers)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				data, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != status {
					t.Errorf("%s %s returned %d, want %d: %s", method, path, resp.StatusCode, status, data)
				}
				return data, resp.Cookies()
			}

			const explainPath = "/admin/v1/diagnostics/explain"
			const explainRequest = `{"entryId":"chat","path":"/v1/chat/completions","model":"test-model"}`
			check(http.MethodPost, explainPath, operatorToken, explainRequest, nil, http.StatusForbidden)
			explainData, _ := check(http.MethodPost, explainPath, adminToken, explainRequest, nil, http.StatusServiceUnavailable)
			var explainError adminv1.APIError
			if err := json.Unmarshal(explainData, &explainError); err != nil {
				t.Fatal(err)
			}
			wantExplainMessage := "no applied plan for explain"
			if mode == "cp" {
				wantExplainMessage = "explain requires the local applied data-plane runtime; split control-plane release records do not include the pinned runtime or its local routing view"
			}
			if explainError.Code != adminv1.ErrorUnavailable || explainError.Message != wantExplainMessage {
				t.Errorf("Explain error = %+v, want unavailable with message %q", explainError, wantExplainMessage)
			}

			const entry = "/admin/v1/namespaces/default/entries/demo"
			const spec = `{"authMode":"trusted","listener":"data","host":"chat.example.test","pathPrefix":"/","matchMode":"by_model","protocol":{"active":"openai-chat@builtin"}}`
			headers := map[string]string{
				adminv1.HeaderSourceKind:       adminv1.SourceKindCRD,
				adminv1.HeaderSourceExternalID: "entry-fixture-uid",
				adminv1.HeaderSourceGeneration: "7",
			}
			check(http.MethodPut, entry, adminToken, spec, headers, http.StatusForbidden)
			check(http.MethodGet, entry, adminToken, "", nil, http.StatusNotFound)
			check(http.MethodPut, entry, operatorToken, spec, nil, http.StatusBadRequest)
			data, _ := check(http.MethodPut, entry, operatorToken, spec, headers, http.StatusOK)
			var mirror adminv1.Entry
			if err := json.Unmarshal(data, &mirror); err != nil || mirror.Meta.Source != (adminv1.Source{
				Kind: adminv1.SourceKindCRD, ExternalID: "entry-fixture-uid", Generation: "7",
			}) || mirror.Meta.UID != "entry-fixture-uid" || mirror.Meta.Revision == "" {
				t.Fatalf("mirror metadata = %+v, decode error = %v", mirror.Meta, err)
			}
			check(http.MethodGet, entry, operatorToken, "", nil, http.StatusOK)
			headers["If-Match"] = "stale"
			check(http.MethodPut, entry, operatorToken, spec, headers, http.StatusPreconditionFailed)
			for _, method := range []string{http.MethodPut, http.MethodDelete} {
				check(method, entry, adminToken, spec, map[string]string{"If-Match": mirror.Meta.Revision}, http.StatusForbidden)
			}
			check(http.MethodDelete, entry, operatorToken, "", map[string]string{"If-Match": mirror.Meta.Revision}, http.StatusForbidden)
			headers["If-Match"] = mirror.Meta.Revision
			headers[adminv1.HeaderSourceExternalID] = "replacement"
			check(http.MethodPut, entry, operatorToken, spec, headers, http.StatusForbidden)
			headers[adminv1.HeaderSourceExternalID] = "entry-fixture-uid"
			headers[adminv1.HeaderSourceGeneration] = "6"
			check(http.MethodPut, entry, operatorToken, spec, headers, http.StatusForbidden)
			data, _ = check(http.MethodGet, entry, operatorToken, "", nil, http.StatusOK)
			var unchanged adminv1.Entry
			if json.Unmarshal(data, &unchanged) != nil || unchanged.Meta.Revision != mirror.Meta.Revision {
				t.Fatal("protected draft changed")
			}
			headers[adminv1.HeaderSourceGeneration] = "7"

			const pool = "/admin/v1/namespaces/default/pools/replicas"
			const poolSpec = `{"kind":"self_hosted","upstreamAuth":"none","protocol":{"active":"openai-chat@builtin"},"discovery":{"source":"selector","port":8080,"selector":{"app":"model"},"bindingId":"fixture-binding"}}`
			headers[adminv1.HeaderSourceExternalID] = "pool-fixture-uid"
			delete(headers, "If-Match")
			poolData, _ := check(http.MethodPut, pool, operatorToken, poolSpec, headers, http.StatusOK)
			headers[adminv1.HeaderSourceExternalID] = "route-fixture-uid"
			routeData, _ := check(http.MethodPut, entry+"/routes/model", operatorToken, `{"model":"model","operationId":"openai.chat","targets":[{"pool":"replicas","weight":100}]}`, headers, 200)
			var backend adminv1.BackendPool
			var route adminv1.ModelRoute
			if json.Unmarshal(poolData, &backend) != nil || json.Unmarshal(routeData, &route) != nil {
				t.Fatal("invalid mirror response")
			}
			const writer = "/admin/v1/namespaces/default/discovery/bindings/fixture-binding/writer"
			check(http.MethodPut, writer, operatorToken,
				`{"poolUid":"pool-fixture-uid","expectedGeneration":"0","writerId":"inferbraid-operator"}`, nil, http.StatusOK)
			const endpoints = "/admin/v1/namespaces/default/discovery/bindings/fixture-binding/endpoints"
			var modelCalls atomic.Int64
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { modelCalls.Add(1); w.WriteHeader(http.StatusOK) }))
			defer model.Close()
			inventory := `{"poolUid":"pool-fixture-uid","writerGeneration":"1","inventoryVersion":"1","endpoints":[{"id":"model","generation":"1","selectable":true,"address":"` + model.URL + `"}]}`
			check(http.MethodPut, endpoints, adminToken, inventory, nil, http.StatusForbidden)
			check(http.MethodPut, endpoints, operatorToken, inventory, nil, http.StatusOK)

			for _, path := range []string{
				"/admin/v1/status", "/admin/v1/release-groups/default/status",
				"/admin/v1/namespaces/default/discovery/bindings",
			} {
				check(http.MethodGet, path, "", "", nil, http.StatusUnauthorized)
				check(http.MethodGet, path, localAdminToken, "", nil, http.StatusUnauthorized)
				statusBody, _ := check(http.MethodGet, path, operatorToken, "", nil, http.StatusOK)
				if strings.HasSuffix(path, "/status") && (!bytes.Contains(statusBody, []byte(`"admission":`)) || bytes.Contains(statusBody, []byte("dataPlanes")) || bytes.Contains(statusBody, []byte("sessionGeneration")) || !bytes.Contains(statusBody, []byte(`"members":{}`))) {
					t.Fatal("missing aggregate or exposed member data")
				}
			}
			check(http.MethodPost, "/admin/v1/releases", operatorToken,
				`{"requestId":"fixture-publication","releaseGroup":"unserved-group"}`, nil, http.StatusForbidden)
			releaseCount := func(want int) {
				t.Helper()
				data, _ := check("GET", "/admin/v1/releases", adminToken, "", nil, 200)
				var list adminv1.ReleaseHistoryList
				if json.Unmarshal(data, &list) != nil || len(list.Items) != want {
					t.Errorf("expected %d releases: %s", want, data)
				}
			}
			releaseCount(0)
			check(http.MethodPost, "/admin/v1/releases", operatorToken, `{"requestId":"partial"}`, nil, 403)
			const receipts = "/admin/v1/release-inventory?releaseGroup=default"
			data, _ = check("GET", receipts, operatorToken, "", nil, 200)
			var manifest adminv1.ReleaseInventory
			if json.Unmarshal(data, &manifest) != nil || manifest.WriterGeneration != 1 || len(manifest.Objects) != 3 || manifest.BaseRevision != "" {
				t.Fatal(string(data))
			}
			batch, err := json.Marshal(adminv1.ReleaseRequest{Inventory: &adminv1.InventoryReplacement{WriterGeneration: manifest.WriterGeneration, Removed: []adminv1.ResourceSelection{}}, RequestID: "fixture-publication", ReleaseGroup: "default", Selections: []adminv1.ResourceSelection{
				{Namespace: "default", Kind: "Entry", Name: "demo", Revision: mirror.Meta.Revision},
				{Namespace: "default", Kind: "BackendPool", Name: "replicas", Revision: backend.Meta.Revision},
				{Namespace: "default", Kind: "ModelRoute", Name: "model", Revision: route.Meta.Revision},
			}})
			if err != nil {
				t.Fatal(err)
			}
			check(http.MethodPost, "/admin/v1/releases", adminToken, string(batch), nil, 403)
			check("POST", "/admin/v1/releases", operatorToken, strings.Replace(string(batch), `"baseRevision":""`, `"baseRevision":"stale"`, 1), nil, 409)
			releaseCount(0)
			releaseData, _ := check(http.MethodPost, "/admin/v1/releases", operatorToken, string(batch), nil, 202)
			check(http.MethodPost, "/admin/v1/releases", adminToken, string(batch), nil, 403)
			check(http.MethodPost, "/admin/v1/releases", operatorToken, string(batch), nil, 202)
			releaseCount(1)
			result, _ := check("GET", "/admin/v1/release-requests?releaseGroup=default&requestId=fixture-publication", operatorToken, "", nil, 200)
			if !bytes.Contains(result, []byte("fixture-publication")) {
				t.Fatal(string(result))
			}
			if calls := modelCalls.Load(); calls != 0 {
				t.Fatalf("unexpected model requests during Admin operations: %d", calls)
			}
			var published adminv1.Release
			if err := json.Unmarshal(releaseData, &published); err != nil || published.ID == "" {
				t.Fatalf("publish did not return a release: %s (%v)", releaseData, err)
			}
			check(http.MethodGet, "/admin/v1/releases/"+published.ID, operatorToken, "", nil, http.StatusOK)

			for _, tt := range []struct{ method, path, body string }{
				{http.MethodGet, "/admin/v1/plugins", ""},
				{http.MethodGet, "/admin/v1/version", ""},
				{http.MethodGet, "/admin/v1/diagnostics", ""},
				{http.MethodGet, "/admin/v1/grpc-status", ""},
				{http.MethodGet, "/admin/v1/snapshot", ""},
				{http.MethodGet, "/admin/v1/namespaces/default/caller-keys", ""},
				{http.MethodPost, "/admin/v1/releases/preview", "{}"},
				{http.MethodPost, "/admin/v1/revocations", "{}"},
				{http.MethodPost, "/admin/v1/withdrawals", "{}"},
				// Dashboard backend endpoints must not widen the Operator grant.
				{http.MethodGet, "/admin/v1/capabilities", ""},
				{http.MethodPost, "/admin/v1/namespaces/default/diagnostics/probe-upstream", `{"kind":"self_hosted","endpoint":"http://127.0.0.1:1"}`},
				{http.MethodGet, "/admin/v1/telemetry/status", ""},
				{http.MethodGet, "/admin/v1/telemetry/overview", ""},
				{http.MethodGet, "/admin/v1/telemetry/logs", ""},
				{http.MethodGet, "/admin/v1/telemetry/caller-keys/stats", ""},
				{http.MethodGet, "/admin/v1/revocations", ""},
			} {
				check(tt.method, tt.path, operatorToken, tt.body, nil, http.StatusForbidden)
			}
			// The Operator grant itself must not declare the new permissions.
			for _, permission := range []string{
				adminv1.PermissionDiagnosticsProbe, adminv1.PermissionRevocationRead, adminv1.PermissionTelemetryRead,
			} {
				if admin.OperatorTokenGrant().Permissions[permission] {
					t.Errorf("Operator token grant declares %s", permission)
				}
			}
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
				_, cookies := check(method, adminSessionPath, operatorToken, "", nil, http.StatusUnauthorized)
				if len(cookies) != 0 {
					t.Errorf("Operator bearer affected the session cookie: %v", cookies)
				}
			}
			_, cookies := check(http.MethodPost, adminSessionPath, "", `{"token":"`+operatorToken+`"}`, nil, http.StatusUnauthorized)
			if len(cookies) != 0 {
				t.Errorf("Operator token in session body issued cookies: %v", cookies)
			}
			_, cookies = check(http.MethodPost, adminSessionPath, adminToken, "", nil, http.StatusOK)
			if len(cookies) != 1 {
				t.Fatalf("Admin login returned %d cookies, want 1", len(cookies))
			}
			check(http.MethodGet, adminSessionPath, operatorToken, "",
				map[string]string{"Cookie": cookies[0].Name + "=" + cookies[0].Value}, http.StatusUnauthorized)
		})
	}
}

// TestMinimalTokenCannotReachDashboardBackendEndpoints checks that a non-Operator
// least-privilege token is also denied the new diagnostics, revocation and
// telemetry read surfaces.
func TestMinimalTokenCannotReachDashboardBackendEndpoints(t *testing.T) {
	t.Parallel()
	server := admin.New(nil, registry.New())
	server.Tokens = map[string]admin.TokenGrant{
		"minimal": {
			Subject:     "minimal-user",
			Permissions: map[string]bool{adminv1.PermissionReleaseRead: true},
		},
	}
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodPost, "/admin/v1/namespaces/default/diagnostics/probe-upstream", `{"kind":"self_hosted","endpoint":"http://127.0.0.1:1"}`},
		{http.MethodGet, "/admin/v1/telemetry/status", ""},
		{http.MethodGet, "/admin/v1/telemetry/overview", ""},
		{http.MethodGet, "/admin/v1/telemetry/logs", ""},
		{http.MethodGet, "/admin/v1/telemetry/caller-keys/stats", ""},
		{http.MethodGet, "/admin/v1/revocations", ""},
	} {
		req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, strings.NewReader(tt.body))
		req.Header.Set("Authorization", "Bearer minimal")
		res := httptest.NewRecorder()
		server.Handler().ServeHTTP(res, req)
		if res.Code != http.StatusForbidden {
			t.Errorf("%s %s returned %d, want 403: %s", tt.method, tt.path, res.Code, res.Body)
		}
	}
}
