package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestReleaseScopeHTTP(t *testing.T) {
	for _, mode := range []string{"merged", "cp"} {
		for _, driver := range []string{"sqlite", "postgres"} {
			t.Run(mode+"/"+driver, func(t *testing.T) {
				ctx := t.Context()
				var st store.Store
				var err error
				if driver == "postgres" {
					dsn := os.Getenv("INFERBRAID_RELEASE_" + strings.ToUpper(mode) + "_EMPTY_POSTGRES_DSN")
					if dsn == "" {
						t.Skip("requires a separate empty disposable database per mode")
					}
					st, err = postgres.Open(dsn)
				} else {
					st, err = sqlite.Open(t.TempDir() + "/scope.db")
				}
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = st.Close(ctx) }()
				rows := func() []store.Object {
					t.Helper()
					r, e := st.(store.Lister).List(ctx, store.ListFilter{})
					if e != nil {
						t.Fatal(e)
					}
					return r
				}
				if len(rows()) != 0 {
					t.Fatal("expected an empty disposable store")
				}
				s := admin.New(st, registry.New())
				coordinator := release.NewCoordinator("default", st, nil)
				s.Coordinator = coordinator
				s.ReleaseSubmitter, err = newReleaseSubmitter(coordinator, st, "default")
				if err != nil {
					t.Fatal(err)
				}
				versions := declarationVersions{store: st}
				s.DeclarationVersions = versions
				for _, token := range []string{"limited", "publisher", "revoked", "logs"} {
					g := s.Tokens["test-token"]
					g.Subject = token
					g.Permissions = maps.Clone(g.Permissions)
					g.ReleaseGroups = map[string]bool{"default": true}
					switch token {
					case "limited":
						g.Namespaces = map[string]bool{"a": true}
					case "publisher":
						delete(g.Permissions, admin.PermissionRollback)
					case "revoked":
						delete(g.Permissions, adminv1.PermissionPluginRead)
					case "logs":
						g.Permissions = map[string]bool{admin.PermissionLogs: true}
					}
					s.Tokens[token] = g
				}
				h := mergedAdminHandler(s.Handler(), nil, versions)
				if mode == "cp" {
					h = cpAdminHandler(s.Handler(), &controlPlaneRuntime{adminToken: "root", store: st, group: "default"}, versions)
				}
				ts := httptest.NewServer(newAdminSurfaceWithOptions(s, h, "root", "", true, true))
				defer ts.Close()
				call := func(token, method, path string, v any, revision string, want int) string {
					t.Helper()
					before := rows()
					raw, e := json.Marshal(v)
					if e != nil {
						t.Fatal(e)
					}
					r, e := http.NewRequestWithContext(ctx, method, ts.URL+"/admin/v1/"+path, bytes.NewReader(raw))
					if e != nil {
						t.Fatal(e)
					}
					r.Header.Set("Authorization", "Bearer "+token)
					if revision != "" {
						r.Header.Set("If-Match", revision)
					}
					res, e := ts.Client().Do(r)
					if e != nil {
						t.Fatal(e)
					}
					defer res.Body.Close()
					b, e := io.ReadAll(res.Body)
					if e != nil || res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" {
						t.Fatalf("%s %s %s = %d want %d: %s", token, method, path, res.StatusCode, want, b)
					}
					if (want >= 400 || method == "GET" || path == "releases/preview") && !reflect.DeepEqual(before, rows()) {
						t.Fatalf("%s %s changed durable state", token, path)
					}
					if method != "PUT" {
						for _, marker := range []string{"private.example.test", "configJson", "failureReason", "inputFingerprint", "preparedAcks", "sessionGeneration", "admissionGeneration", "connectionGeneration", "dp-private-fixture", `"members"`, `"dataPlanes"`} {
							if bytes.Contains(b, []byte(marker)) {
								t.Fatalf("unsafe %s: %s", path, b)
							}
						}
						for _, record := range coordinator.Snapshot().Releases {
							if len(record.Plan) > 0 && bytes.Contains(b, []byte(base64.StdEncoding.EncodeToString(record.Plan))) {
								t.Fatal("plan bytes escaped")
							}
						}
					}
					return string(b)
				}
				entry := func(ns, rev, host string) adminv1.ResourceSelection {
					t.Helper()
					body := call("root", "PUT", "namespaces/"+ns+"/entries/chat", adminv1.EntrySpec{Host: host, Listener: "data", PathPrefix: "/", MatchMode: "by_model", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}}, rev, 200)
					var e adminv1.Entry
					if err := json.Unmarshal([]byte(body), &e); err != nil {
						t.Fatal(err)
					}
					return adminv1.ResourceSelection{Namespace: ns, Kind: "Entry", Name: "chat", Revision: e.Meta.Revision}
				}
				a := entry("a", "", "a.private.example.test")
				b := entry("b", "", "b.private.example.test")
				initial := adminv1.ReleaseRequest{RequestID: "one", ReleaseGroup: "default", Selections: []adminv1.ResourceSelection{a, b}}
				publish := func(r adminv1.ReleaseRequest) string {
					t.Helper()
					body := call("root", "POST", "releases", r, "", 202)
					var result adminv1.Release
					if json.Unmarshal([]byte(body), &result) != nil || result.CandidateRevision == "" || result.CandidateRevision == r.BaseRevision {
						t.Fatal(body)
					}
					return result.CandidateRevision
				}
				call("root", "POST", "releases/preview", adminv1.PreviewRequest{ReleaseGroup: "default", Selections: initial.Selections}, "", 200)
				rev := publish(initial)
				ack, nack, err := coordinator.HandleHello(ctx, syncv1.Hello{InstanceID: "dp-private-fixture", SyncVersions: []string{"sync/v1"}})
				if err != nil || nack != nil || ack.SessionGeneration == "" {
					t.Fatal("missing live session", err, nack)
				}
				paths := []string{"releases/one", "release-groups/default/status"}
				if mode == "cp" {
					paths = append(paths, "status", "diagnostics")
				}
				for _, path := range paths {
					body := call("root", "GET", path, nil, "", 200)
					if path != "releases/one" {
						var view struct {
							Summary *admin.MemberSummary `json:"memberSummary"`
							Status  struct {
								Summary *admin.MemberSummary `json:"memberSummary"`
							} `json:"status"`
						}
						if err := json.Unmarshal([]byte(body), &view); err != nil {
							t.Fatal(err)
						}
						summary := view.Summary
						if path == "diagnostics" {
							summary = view.Status.Summary
						}
						if summary == nil || *summary != (admin.MemberSummary{Registered: 1}) {
							t.Fatalf("%s: expected a registered but unadmitted DP, got %s", path, body)
						}
					}
				}
				call("root", "POST", "releases", initial, "", 202)
				for _, path := range []string{"releases?limit=1", "releases/one", "release-groups/default/status"} {
					call("root", "GET", path, nil, "", 200)
					if strings.Contains(call("limited", "GET", path, nil, "", 200), b.Revision) {
						t.Fatal("foreign revision escaped")
					}
				}
				call("limited", "GET", "releases?releaseGroup=other", nil, "", 403)
				capView := call("logs", "GET", "capabilities", nil, "", 200)
				if !strings.Contains(capView, "telemetry.logs") || strings.Contains(capView, "telemetry.overview") || !strings.Contains(capView, "operationId") {
					t.Fatal(capView)
				}
				call("logs", "GET", "telemetry/status", nil, "", 403)
				cropped := adminv1.ReleaseRequest{RequestID: "crop", ReleaseGroup: "default", BaseRevision: rev, Selections: []adminv1.ResourceSelection{a}}
				for _, token := range []string{"limited", "root", "revoked"} {
					call(token, "POST", "releases", cropped, "", 403)
				}
				call("root", "POST", "releases", map[string]any{"complete": true, "selections": cropped.Selections}, "", 400)
				call("revoked", "POST", "releases", initial, "", 403)
				next := initial
				next.RequestID = "two"
				next.BaseRevision = rev
				next.Selections = []adminv1.ResourceSelection{entry("a", a.Revision, "new.private.example.test"), b}
				second := publish(next)
				restore := initial
				restore.RequestID = "restore"
				restore.BaseRevision = second
				call("publisher", "POST", "releases", restore, "", 403)
				call("limited", "POST", "releases", restore, "", 403)
				if publish(restore) == rev {
					t.Fatal("rollback reused revision")
				}
				call("root", "DELETE", "namespaces/b/entries/chat", nil, b.Revision, 204)
				cropped.BaseRevision = coordinator.Snapshot().CommittedRevision
				cropped.Selections = next.Selections[:1]
				call("limited", "POST", "releases", cropped, "", 403)
				// A full owner can retire the deleted entry. Replays must
				// still authorize the old two-namespace baseline.
				last := publish(cropped)
				call("limited", "POST", "releases", cropped, "", 403)
				// Remove the independent proof only in this disposable fixture.
				for _, row := range rows() {
					if row.Key.Kind == "immutable_plan" {
						if err := st.Txn(ctx, func(tx store.Txn) error { return tx.Delete(ctx, row.Key, row.Revision) }); err != nil {
							t.Fatal(err)
						}
					}
				}
				cropped.RequestID = "missing-proof"
				cropped.BaseRevision = last
				call("root", "POST", "releases", cropped, "", 403)

			})
		}
	}
}
