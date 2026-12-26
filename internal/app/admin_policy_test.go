package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/store"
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
			s.Coordinator = release.NewCoordinator("default", st, nil)
			h := newAdminSurfaceWithOptions(s, base, "root", "", true, true)
			for _, ns := range []string{"a", "b"} {
				req := httptest.NewRequestWithContext(t.Context(), "PUT", "/admin/v1/namespaces/"+ns+"/entries/same", strings.NewReader(`{"host":"`+ns+`.example.test"}`))
				req.Header.Set("Authorization", "Bearer root")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != 200 {
					t.Fatal(rec.Code, rec.Body.String())
				}
			}
			before, err := st.List(t.Context(), store.ListFilter{})
			if err != nil {
				t.Fatal(err)
			}
			// Close each listener before changing grants to simulate revocation
			// without mutating a live server's token map concurrently.
			run := func(test func(func(string, string, int) string)) {
				t.Helper()
				ts := httptest.NewServer(h)
				defer ts.Close()
				test(func(method, path string, want int) string {
					t.Helper()
					req, err := http.NewRequestWithContext(t.Context(), method, ts.URL+"/admin/v1/"+path, strings.NewReader(`{"host":"changed.example.test"}`))
					if err != nil {
						t.Fatal(err)
					}
					req.Header.Set("Authorization", "Bearer limited")
					res, err := ts.Client().Do(req)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = res.Body.Close() }()
					data, err := io.ReadAll(res.Body)
					if err != nil || res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(data), "b.example.test") {
						t.Errorf("%s %s got %d want %d: %s (%v)", method, path, res.StatusCode, want, data, err)
					}
					return string(data)
				})
			}
			const path = "namespaces/a/entries/same"
			run(func(call func(string, string, int) string) {
				call("GET", path, 200)
				call("PUT", path, 403)
				call("DELETE", path, 403)
				for _, p := range []string{"namespaces/b/entries/same", "plugins", "status", "snapshot", "telemetry/logs?namespace=a&releaseGroup=default&cursor=1", "telemetry/caller-keys/stats?namespace=a&releaseGroup=default", "telemetry/overview?namespace=a&releaseGroup=other", "releases/x", "release-groups/default/status", "diagnostics", "grpc-status"} {
					call("GET", p, 403)
				}
			})
			g.Permissions[adminv1.PermissionSnapshotRead] = true
			g.Permissions[adminv1.PermissionStatusRead] = true
			g.Permissions[adminv1.PermissionReleaseRead] = true
			g.Permissions[adminv1.PermissionPoolRead] = true
			run(func(call func(string, string, int) string) {
				if !strings.Contains(call("GET", "snapshot", 200), "a.example.test") {
					t.Error("missing authorized entry")
				}
				call("GET", "release-groups/default/status", 200)
				call("GET", "release-groups/other/status", 403)
				call("GET", "releases?releaseGroup=other&cursor=z", 403)
			})
			delete(g.Permissions, adminv1.PermissionEntryRead)
			delete(g.Permissions, adminv1.PermissionStatusRead)
			snap := release.Snapshot{ReleaseGroup: "default", Releases: map[string]release.ReleaseRecord{}}
			for _, id := range []string{"z", "y", "private"} {
				group := "default"
				if id == "private" {
					group = "other"
				}
				snap.Releases[id] = release.ReleaseRecord{ReleaseGroup: group, Plan: []byte(`{"selectedDeclarations":[{"namespace":"a","kind":"pool","name":"same","revision":"1"}]}`)}
			}
			s.Coordinator = policySnapshot{snap}
			run(func(call func(string, string, int) string) {
				call("GET", path, 403)
				call("GET", "release-groups/default/status", 403)
				if body := call("GET", "snapshot", 200); !strings.Contains(body, `"entries":[]`) || strings.Contains(body, "a.example.test") {
					t.Errorf("revoked entry visible: %s", body)
				}
				for q, want := range map[string]string{"?limit=1": `"nextCursor":"z"`, "?cursor=z": `"id":"y"`, "?cursor=private": `"items":[]`} {
					if body := call("GET", "releases"+q, 200); !strings.Contains(body, want) || strings.Contains(body, "private") {
						t.Errorf("invalid page %s: %s", q, body)
					}
				}
			})
			delete(s.Tokens, "limited")
			run(func(call func(string, string, int) string) { call("GET", path, 401) })
			after, err := st.List(t.Context(), store.ListFilter{})
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("unexpected store change: %v", err)
			}
		})
	}
}

type policySnapshot struct{ data release.Snapshot }

func (p policySnapshot) Snapshot() release.Snapshot { return p.data }
