package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

func TestAdminPolicyBothModes(t *testing.T) {
	for _, mode := range []string{"merged", "cp"} {
		t.Run(mode, func(t *testing.T) {
			st, err := sqlite.Open(t.TempDir() + "/policy.db")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close(t.Context()) }()
			s := admin.New(st, registry.New())
			g := admin.TokenGrant{Subject: "reader", Permissions: map[string]bool{adminv1.PermissionTelemetryRead: true, adminv1.PermissionEntryRead: true}, Namespaces: map[string]bool{"a": true}, ReleaseGroups: map[string]bool{"default": true}}
			s.Tokens["limited"] = g
			base := mergedAdminHandler(s.Handler(), nil, declarationVersions{store: st})
			if mode == "cp" {
				base = cpAdminHandler(s.Handler(), &controlPlaneRuntime{adminToken: "root"}, declarationVersions{store: st})
			}
			h := mergedAdminAuthorization(s, base, "root", true)
			check := func(path string, want int) {
				t.Helper()
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/"+path, nil)
				req.Header.Set("Authorization", "Bearer limited")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != want || strings.Contains(rec.Body.String(), "b.example.test") {
					t.Errorf("%s got %d want %d", path, rec.Code, want)
				}
			}
			for _, ns := range []string{"a", "b"} {
				req := httptest.NewRequestWithContext(t.Context(), "PUT", "/admin/v1/namespaces/"+ns+"/entries/same", strings.NewReader(`{"host":"`+ns+`.example.test"}`))
				req.Header.Set("Authorization", "Bearer root")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != 200 {
					t.Fatal(rec.Code, rec.Body.String())
				}
			}
			check("namespaces/a/entries/same", 200)
			for _, path := range []string{"namespaces/b/entries/same", "plugins", "status", "snapshot", "telemetry/logs?namespace=a&releaseGroup=default&cursor=1", "telemetry/caller-keys/stats?namespace=a&releaseGroup=default", "telemetry/overview?namespace=a&releaseGroup=other", "releases?releaseGroup=other&cursor=x", "releases/x"} {
				check(path, 403)
			}
			delete(g.Permissions, adminv1.PermissionEntryRead)
			check("namespaces/a/entries/same", 403)
			delete(s.Tokens, "limited")
			check("namespaces/a/entries/same", 401)
		})
	}
}
