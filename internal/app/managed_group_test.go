package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestManagedGroupAcrossListeners(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			ctx := t.Context()
			var st store.Store
			var err error
			if driver == "postgres" {
				dsn := os.Getenv("INFERBRAID_SCOPE_EMPTY_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("requires an empty disposable PostgreSQL database")
				}
				st, err = postgres.Open(dsn)
			} else {
				st, err = sqlite.Open(t.TempDir() + "/groups.db")
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close(ctx) }()
			list := func() []store.Object {
				rows, err := st.(store.Lister).List(ctx, store.ListFilter{})
				if err != nil {
					t.Fatal(err)
				}
				return rows
			}
			if len(list()) != 0 {
				t.Fatal("expected empty fixture store")
			}
			owner := admin.New(st, nil)
			if err := owner.BindOperator(ctx, "machine", "default", "default", admin.OperatorTokenGrant()); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequestWithContext(ctx, "PUT", "/admin/v1/namespaces/default/entries/chat", strings.NewReader("{}"))
			r.Header.Set("Authorization", "Bearer machine")
			r.Header.Set(adminv1.HeaderSourceKind, "crd")
			r.Header.Set(adminv1.HeaderSourceExternalID, "entry-uid")
			r.Header.Set(adminv1.HeaderSourceGeneration, "1")
			out := httptest.NewRecorder()
			owner.Handler().ServeHTTP(out, r)
			if out.Code != 200 {
				t.Fatal(out.Body.String())
			}

			var generation uint64
			for _, mode := range []string{"merged", "cp"} {
				generation++
				t.Run(mode, func(t *testing.T) {
					other := admin.New(st, nil)
					other.Coordinator = release.NewCoordinator("other", st, nil)
					versions := declarationVersions{store: st}
					h := mergedAdminHandler(other.Handler(), nil, versions)
					if mode == "cp" {
						h = cpAdminHandler(other.Handler(), &controlPlaneRuntime{adminToken: "root"}, versions)
					}
					ts := httptest.NewServer(newAdminSurfaceWithOptions(other, h, "root", "", true, true))
					defer ts.Close()
					put := func(name, body, rev string, want int) string {
						t.Helper()
						req, err := http.NewRequestWithContext(t.Context(), "PUT", ts.URL+"/admin/v1/namespaces/"+mode+"/entries/"+name, strings.NewReader(body))
						if err != nil {
							t.Fatal(err)
						}
						req.Header.Set("Authorization", "Bearer root")
						if rev != "" {
							req.Header.Set("If-Match", rev)
						}
						res, err := ts.Client().Do(req)
						if err != nil {
							t.Fatal(err)
						}
						defer func() { _ = res.Body.Close() }()
						data, err := io.ReadAll(res.Body)
						if err != nil || res.StatusCode != want {
							t.Fatalf("PUT %s: HTTP %d %s (%v)", name, res.StatusCode, data, err)
						}
						if want != 200 {
							return ""
						}
						var entry adminv1.Entry
						if json.Unmarshal(data, &entry) != nil || entry.Meta.Revision == "" {
							t.Fatal("missing revision")
						}
						return entry.Meta.Revision
					}
					rev := put("chat", `{"releaseGroup":"other"}`, "", 200)
					before := list()
					for _, body := range []string{`{"releaseGroup":"default"}`, `{}`} {
						put("new", body, "", 403)
						put("chat", body, rev, 403)
					}
					if !reflect.DeepEqual(before, list()) {
						t.Fatal("denial changed drafts, version archive or release state")
					}

					// A legitimate transfer must not race a foreign write into the group.
					actor := admin.TokenGrant{Subject: "maintainer", Permissions: map[string]bool{admin.PermissionTransfer: true}}
					done := make(chan error, 1)
					go func() {
						done <- owner.TransferOperator(ctx, actor, admin.TransferRequest{Group: "default", Namespace: "default", ExpectedGeneration: generation, NextWriter: fmt.Sprintf("operator-%d", generation+1)})
					}()
					put("late", `{"releaseGroup":"default"}`, "", 403)
					if err := <-done; err != nil {
						t.Fatal(err)
					}
					after := list()
					if len(after) != len(before)+1 {
						t.Fatal("expected only the new audit row")
					}
					for _, obj := range before {
						if obj.Key.Kind == "admin_ownership" {
							continue
						}
						got, err := st.Snapshot(ctx, obj.Key)
						if err != nil || !reflect.DeepEqual(got, obj) {
							t.Fatal("handoff changed unrelated state", obj.Key, err)
						}
					}
					put("chat", `{"releaseGroup":"other","host":"chat.example.test"}`, rev, 200)
				})
			}
		})
	}
}
