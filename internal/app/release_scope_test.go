package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/cli"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestReleaseScopeHTTP(t *testing.T)     { testPublicationHTTP(t, "RELEASE") }
func TestMachineInventoryHTTP(t *testing.T) { testPublicationHTTP(t, "MACHINE") }

func testPublicationHTTP(t *testing.T, suite string) {
	for _, mode := range []string{"merged", "cp"} {
		for _, driver := range []string{"sqlite", "postgres"} {
			t.Run(mode+"/"+driver, func(t *testing.T) {
				ctx := t.Context()
				var st store.Store
				var err error
				if driver == "postgres" {
					dsn := os.Getenv("INFERBRAID_" + suite + "_" + strings.ToUpper(mode) + "_EMPTY_POSTGRES_DSN")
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
				for _, token := range []string{"limited", "publisher", "revoked", "logs", "delegate"} {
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
				if suite == "MACHINE" {
					if err := s.BindOperator(ctx, "writer", "default", "default", admin.OperatorTokenGrant()); err != nil {
						t.Fatal(err)
					}
				}
				h := mergedAdminHandler(s.Handler(), nil, versions)
				if mode == "cp" {
					h = cpAdminHandler(s.Handler(), &controlPlaneRuntime{adminToken: "root", store: st, group: "default"}, versions)
				}
				surface := newAdminSurfaceWithOptions(s, h, "root", "", true, true)
				var submissions atomic.Int32
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && r.URL.Path == "/admin/v1/releases" {
						submissions.Add(1)
					}
					surface.ServeHTTP(w, r)
				}))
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
					if token == "writer" && method == "PUT" {
						r.Header.Set(adminv1.HeaderSourceKind, adminv1.SourceKindCRD)
						r.Header.Set(adminv1.HeaderSourceExternalID, "uid-"+strings.TrimPrefix(path, "namespaces/default/entries/"))
						r.Header.Set(adminv1.HeaderSourceGeneration, "1")
					}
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
				if suite == "MACHINE" {
					verifyMachineInventory(t, s, call)
					return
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
				freeze := func(token string, r adminv1.ReleaseRequest) adminv1.ReleaseRequest {
					t.Helper()
					body := call(token, "POST", "releases/preview", adminv1.PreviewRequest{RequestID: r.RequestID, ReleaseGroup: r.ReleaseGroup, BaseRevision: r.BaseRevision, Selections: r.Selections}, "", 200)
					var p adminv1.PreviewResponse
					if json.Unmarshal([]byte(body), &p) != nil || p.PreviewRef == "" {
						t.Fatal(body)
					}
					r.PreviewRef = p.PreviewRef
					return r
				}
				publish := func(r adminv1.ReleaseRequest) string {
					if r.PreviewRef == "" {
						r = freeze("root", r)
					}
					t.Helper()
					body := call("root", "POST", "releases", r, "", 202)
					var result adminv1.Release
					if json.Unmarshal([]byte(body), &result) != nil || result.CandidateRevision == "" || result.CandidateRevision == r.BaseRevision {
						t.Fatal(body)
					}
					return result.CandidateRevision
				}
				call("root", "POST", "releases/preview", adminv1.PreviewRequest{ReleaseGroup: "default", Selections: initial.Selections}, "", 200)
				call("root", "POST", "releases", initial, "", 403)
				initial = freeze("root", initial)
				changed := initial
				changed.RequestID = "different"
				call("root", "POST", "releases", changed, "", 409)
				g := s.Tokens["root"]
				g.AuthorizationVersion++
				s.Tokens["root"] = g
				call("root", "POST", "releases", initial, "", 409)
				initial = freeze("root", initial)
				stale := initial
				stale.RequestID = "stale"
				stale = freeze("root", stale)
				changed = initial
				changed.Selections = initial.Selections[:1]
				call("root", "POST", "releases", changed, "", 409)
				rev := publish(initial)
				retry := func(token string, req adminv1.ReleaseRequest) cli.Result {
					t.Helper()
					client, err := cli.New(cli.Config{Endpoint: ts.URL, BearerToken: token, HTTPClient: ts.Client()})
					if err != nil {
						t.Fatal(err)
					}
					before, count := rows(), submissions.Load()
					result := client.Publish(ctx, cli.PublishOptions{ReleaseID: req.RequestID, ReleaseGroup: req.ReleaseGroup, BaseRevision: req.BaseRevision, Selections: req.Selections})
					if count != submissions.Load() || !reflect.DeepEqual(before, rows()) {
						t.Fatal("CLI retry submitted or mutated state")
					}
					return result
				}
				if got := retry("root", initial); got.Revision != rev || got.ReleaseID != "one" {
					t.Fatalf("CLI lost original release: %+v", got)
				}
				changed = initial
				changed.Selections = []adminv1.ResourceSelection{b, a}
				if got := retry("root", changed); got.Outcome != cli.OutcomeConflict || got.Revision != "" {
					t.Fatalf("CLI accepted reordered input: %+v", got)
				}
				if got := retry("publisher", initial); got.Revision != "" || got.State != "" {
					t.Fatal("CLI returned another publisher's result")
				}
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

				call("root", "POST", "releases", stale, "", 409)
				const lookup = "release-requests?releaseGroup=default&requestId=one"
				if !strings.Contains(call("root", "GET", lookup, nil, "", 200), rev) || publish(initial) != rev || len(coordinator.Snapshot().Releases) != 1 {
					t.Fatal("lost response created a second release")
				}
				call("limited", "GET", lookup, nil, "", 403)
				g.AuthorizationVersion++
				s.Tokens["root"] = g
				call("root", "GET", lookup, nil, "", 403)
				if got := retry("root", initial); got.Revision != "" || got.State != "" {
					t.Fatal("CLI returned a result after grant change")
				}
				call("root", "POST", "releases", initial, "", 403)
				g.AuthorizationVersion--
				s.Tokens["root"] = g
				changed = initial
				changed.Selections = changed.Selections[:1]
				call("root", "POST", "releases", changed, "", 409)
				initial.PreviewRef = ""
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
				if !strings.Contains(call("root", "GET", lookup, nil, "", 200), rev) {
					t.Fatal("lookup returned later desired revision")
				}
				restore := initial
				restore.RequestID = "restore"
				restore.BaseRevision = second
				// A real preview and cursor must not retain the delegate's former
				// permissions. Keep the identity and authorization version fixed.
				intent := freeze("delegate", restore)
				const history = "releases?releaseGroup=default&limit=1"
				var first, secondPage adminv1.ReleaseHistoryList
				if json.Unmarshal([]byte(call("delegate", "GET", history, nil, "", 200)), &first) != nil || len(first.Items) != 1 || first.NextCursor == "" || first.NextCursor != first.Items[0].ID {
					t.Fatal("expected a usable release history cursor")
				}
				page := history + "&cursor=" + url.QueryEscape(first.NextCursor)
				visible := call("delegate", "GET", page, nil, "", 200)
				if json.Unmarshal([]byte(visible), &secondPage) != nil || len(secondPage.Items) != 1 || secondPage.Items[0].CandidateRevision != rev {
					t.Fatal("cursor did not return the earlier release")
				}
				before := coordinator.Snapshot()
				grant := s.Tokens["delegate"]
				delete(grant.Permissions, adminv1.PermissionReleaseCreate)
				delete(grant.Permissions, adminv1.PermissionReleaseRead)
				denied, err := json.Marshal(adminv1.APIError{Code: adminv1.ErrorForbidden, Message: "permission or resource scope denied", Status: http.StatusForbidden})
				if err != nil {
					t.Fatal(err)
				}
				for _, body := range []string{
					call("delegate", "POST", "releases", intent, "", 403),
					call("delegate", "GET", page, nil, "", 403),
				} {
					if strings.TrimSpace(body) != string(denied) {
						t.Fatal("denied replay returned more than the generic authorization error")
					}
				}
				if !reflect.DeepEqual(before, coordinator.Snapshot()) || call("root", "GET", page, nil, "", 200) != visible {
					t.Fatal("denied replay changed release state or authorized history")
				}
				// The independent owner can still preview and publish the same intent.
				call("publisher", "POST", "releases", restore, "", 403)
				call("limited", "POST", "releases", restore, "", 403)
				if publish(restore) == rev {
					t.Fatal("rollback reused revision")
				}
				call("root", "DELETE", "namespaces/b/entries/chat", nil, b.Revision, 204)
				const impact = "/plugins/openai-chat/versions/builtin/impact?releaseGroup=default"
				call("limited", "GET", "namespaces/a"+impact, nil, "", 403)
				delta := call("root", "GET", "namespaces/b"+impact, nil, "", 200)
				if !strings.Contains(delta, `"change":"removed"`) || !strings.Contains(delta, coordinator.Snapshot().CommittedRevision) {
					t.Fatal(delta)
				}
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

func verifyMachineInventory(t *testing.T, s *admin.Server, call func(string, string, string, any, string, int) string) {
	t.Helper()
	const entries = "namespaces/default/entries/"
	const inventory = "release-inventory?releaseGroup=default"
	const lookup = "release-requests?releaseGroup=default&requestId=replace"
	for _, name := range []string{"active", "spare"} {
		call("writer", "PUT", entries+name, adminv1.EntrySpec{Host: name + ".example.test", Listener: "data", PathPrefix: "/", MatchMode: "by_model", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"}}, "", 200)
	}
	read := func() adminv1.ReleaseInventory {
		var inv adminv1.ReleaseInventory
		body := call("writer", "GET", inventory, nil, "", 200)
		if json.Unmarshal([]byte(body), &inv) != nil || len(inv.Objects) != 2 || inv.WriterGeneration != 1 {
			t.Fatal(body)
		}
		return inv
	}
	inv := read()
	call("root", "GET", inventory, nil, "", 403)
	call("writer", "GET", lookup, nil, "", 404)
	req := adminv1.ReleaseRequest{RequestID: "first", ReleaseGroup: "default", Selections: inv.Objects, Inventory: &adminv1.InventoryReplacement{WriterGeneration: 1, Removed: []adminv1.ResourceSelection{}}}
	post := func(code int) string { return call("writer", "POST", "releases", req, "", code) }
	post(202)
	inv = read()
	if inv.BaseRevision == "" {
		t.Fatal("no committed baseline")
	}
	req.BaseRevision = inv.BaseRevision
	req.RequestID = "replace"
	req.Selections = inv.Objects[:1]
	post(403)
	req.Inventory.Removed = inv.Objects
	post(403)
	req.Selections = nil
	post(403)
	req.Selections = inv.Objects[:1]
	req.Inventory.Removed = inv.Objects[1:]
	req.Inventory.WriterGeneration = 2
	post(403)
	req.Inventory.WriterGeneration = 1
	req.BaseRevision = "stale"
	post(409)
	req.BaseRevision = inv.BaseRevision
	var result adminv1.Release
	if json.Unmarshal([]byte(post(202)), &result) != nil || result.ID == "" {
		t.Fatal("no release")
	}
	if !strings.Contains(call("writer", "GET", lookup, nil, "", 200), result.CandidateRevision) {
		t.Fatal("lost response")
	}
	post(202)
	req.Inventory.Removed = nil
	post(409)
	req.Inventory.Removed = inv.Objects[1:]
	if after := read(); after.BaseRevision != result.CandidateRevision || !reflect.DeepEqual(after.Objects, inv.Objects) {
		t.Fatal("replacement mutated protected drafts")
	}
	call("writer", "GET", entries+"spare", nil, "", 200)
	actor := admin.TokenGrant{Subject: "transfer", Permissions: map[string]bool{admin.PermissionTransfer: true}}
	if err := s.TransferOperator(t.Context(), actor, admin.TransferRequest{Group: "default", Namespace: "default", BaseRevision: result.CandidateRevision, NextWriter: "next", ExpectedGeneration: 1}); err != nil {
		t.Fatal(err)
	}
	post(403)
	call("writer", "GET", inventory, nil, "", 403)
	call("writer", "GET", lookup, nil, "", 403)
	next := admin.OperatorTokenGrant()
	next.Subject = "next"
	next.WriterGeneration = 2
	if err := s.BindOperator(t.Context(), "next", "default", "default", next); err != nil {
		t.Fatal(err)
	}
	call("next", "GET", lookup, nil, "", 403)
	call("next", "POST", "releases", req, "", 403)
}
