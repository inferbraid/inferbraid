package contracts_test

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
	"github.com/inferbraid/inferbraid/internal/testutil"
)

func TestAdminOpenAPIOperationCoverage(t *testing.T) {
	t.Parallel()
	doc := loadAdminOpenAPI(t)
	// ServeMux does not expose an iterator. Read the actual registration list
	// so a new mux route cannot pass just because it is absent from both lists.
	source, err := parser.ParseFile(token.NewFileSet(), "../../internal/control/admin/server.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{
		"GET /admin/v1/diagnostics": false, "GET /admin/v1/grpc-status": false,
		"GET /admin/v1/session": false, "POST /admin/v1/session": false, "DELETE /admin/v1/session": false,
		"GET /metrics": false,
	}
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Name.Name != "routes" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
				return true
			}
			pattern, ok := call.Args[0].(*ast.BasicLit)
			if !ok || pattern.Kind != token.STRING {
				t.Fatal("Admin registration is not a literal HTTP pattern; update route coverage")
			}
			route, err := strconv.Unquote(pattern.Value)
			if err != nil {
				t.Fatal(err)
			}
			if _, exists := routes[route]; exists {
				t.Fatalf("duplicate route %s", route)
			}
			routes[route] = false
			return true
		})
	}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			key := method + " " + path
			t.Run(key, func(t *testing.T) {
				if _, exists := routes[key]; !exists {
					t.Errorf("documented operation is not in the live route inventory: %s", key)
				}
				routes[key] = true
				checkAdminOperationSecurity(t, doc, path, method, op)
				if (method == http.MethodPut || method == http.MethodPost) && path != "/admin/v1/session" {
					requestSchema(t, op)
				}
				status := http.StatusOK
				switch {
				case method == http.MethodDelete:
					status = http.StatusNoContent
				case key == "GET /admin/v1/grpc-status":
					status = http.StatusNotImplemented
				case method == http.MethodPost && (path == "/admin/v1/releases" || path == "/admin/v1/revocations" || path == "/admin/v1/withdrawals"):
					status = http.StatusAccepted
				}
				switch key {
				case "GET /metrics":
					res := op.Responses.Status(status)
					if res == nil || res.Value.Content.Get("text/plain") == nil || res.Value.Content.Get("text/plain").Schema == nil {
						t.Error("metrics has no plaintext response schema")
					}
				default:
					if status == http.StatusNoContent {
						res := op.Responses.Status(status)
						if res == nil || len(res.Value.Content) != 0 {
							t.Error("DELETE must document 204 without a body")
						}
					} else {
						adminResponseSchema(t, op, status)
					}
				}
			})
		}
	}
	for key, covered := range routes {
		if !covered {
			t.Errorf("live route has no OpenAPI operation: %s", key)
		}
	}
}

func checkAdminOperationSecurity(t *testing.T, doc *openapi3.T, path, method string, op *openapi3.Operation) {
	t.Helper()
	got := doc.Security
	if op.Security != nil {
		got = *op.Security
	}
	bearer := openapi3.SecurityRequirement{"bearerAuth": {}}
	cookie := openapi3.SecurityRequirement{"dashboardSession": {}}
	var want openapi3.SecurityRequirements
	switch path {
	case "/healthz", "/readyz":
	case "/metrics":
		want = openapi3.SecurityRequirements{bearer}
	case "/admin/v1/session":
		return // Login, status checks, and logout each have their own rules.
	default:
		if method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions {
			cookie["dashboardUIHeader"] = []string{}
		}
		want = openapi3.SecurityRequirements{bearer, cookie}
	}
	if (len(got) != 0 || len(want) != 0) && !reflect.DeepEqual(got, want) {
		t.Errorf("effective security requirements = %v, want %v", got, want)
	}
}

func TestAdminOpenAPIPoolDraftWithoutKind(t *testing.T) {
	t.Parallel()
	doc := loadAdminOpenAPI(t)
	handler := newAdminContractServer(t).Handler()
	const path = "/admin/v1/namespaces/default/pools/unfinished"
	const body = `{"upstreamModel":"example"}`
	item := doc.Paths.Find("/admin/v1/namespaces/{ns}/pools/{name}")
	put := adminCall(t, handler, http.MethodPut, path, body, http.StatusOK)
	get := adminCall(t, handler, http.MethodGet, path, "", http.StatusOK)
	const snapshot = "/admin/v1/snapshot"
	export := adminCall(t, handler, http.MethodGet, snapshot, "", http.StatusOK)
	checkRequest(t, item.Put, body, true)
	for _, response := range []*httptest.ResponseRecorder{put, get} {
		value := jsonValue(t, response.Body.String()).(map[string]any)
		if kind := value["spec"].(map[string]any)["kind"]; kind != "" {
			t.Fatalf("unfinished pool kind = %v, expected empty string", kind)
		}
	}
	checkAdminResponse(t, item.Put, put)
	checkAdminResponse(t, item.Get, get)
	checkAdminResponse(t, doc.Paths.Find(snapshot).Get, export)
	exported := jsonValue(t, export.Body.String()).(map[string]any)["resources"].(map[string]any)["pools"].([]any)
	if len(exported) != 1 || !reflect.DeepEqual(exported[0], jsonValue(t, get.Body.String())) {
		t.Fatalf("snapshot did not export the unchanged draft: %v", exported)
	}
	// Both values decode to drafts without the external pool constraints.
	for i, body := range []string{`{"kind":null}`, `{"kind":"future-kind"}`} {
		checkRequest(t, item.Put, body, true)
		checkAdminResponse(t, item.Put, adminCall(t, handler, http.MethodPut, path+"-"+strconv.Itoa(i), body, http.StatusOK))
	}
}

func TestAdminOpenAPIWithdrawalConfirmations(t *testing.T) {
	t.Parallel()
	doc := loadAdminOpenAPI(t)
	server := newAdminContractServer(t)
	server.Withdrawals = withdrawal.New(server.Store)
	handler := server.Handler()
	const base = "/admin/v1/withdrawals"
	adminCall(t, handler, http.MethodPost, base,
		`{"requestId":"withdraw","releaseGroup":"default","instanceId":"dp","admissionGeneration":"1","coverageVersion":"cov","ingressCoverage":["ingress"]}`,
		http.StatusAccepted)
	const path = base + "/withdraw"
	const ingress = "/ingress-confirmation"
	const termination = "/termination-confirmation"
	ingressOp := doc.Paths.Find(base + "/{id}" + ingress).Put
	terminationOp := doc.Paths.Find(base + "/{id}" + termination).Put
	for _, invalid := range []string{`{}`, `{"evidence":"terminated"}`, `{"evidence":"hand off"}`} {
		res := adminCall(t, handler, http.MethodPut, path+ingress, invalid, http.StatusBadRequest)
		checkRequest(t, ingressOp, invalid, false)
		checkAdminResponse(t, ingressOp, res)
	}
	const handoff = `{"evidence":"handoff","generation":"cov"}`
	const isolated = `{"evidence":"\u00a0isolated\t","generation":"cov"}`
	checkRequest(t, ingressOp, handoff, true)
	checkRequest(t, ingressOp, isolated, true)
	confirmed := adminCall(t, handler, http.MethodPut, path+ingress, isolated, http.StatusOK)
	checkAdminResponse(t, ingressOp, confirmed)
	if value := jsonValue(t, confirmed.Body.String()).(map[string]any); value["ingressConfirmed"] != true || value["evidence"] != "isolated" {
		t.Fatalf("expected normalized isolation evidence: %s", confirmed.Body)
	}
	const proof = `{"evidence":"platform proof"}`
	checkRequest(t, terminationOp, `{}`, true)
	checkRequest(t, terminationOp, proof, true)
	checkAdminResponse(t, terminationOp, adminCall(t, handler, http.MethodPut, path+termination, `{`, http.StatusBadRequest))
	terminated := adminCall(t, handler, http.MethodPut, path+termination, proof, http.StatusOK)
	checkAdminResponse(t, terminationOp, terminated)
	if value := jsonValue(t, terminated.Body.String()).(map[string]any); value["terminationConfirmed"] != true || value["evidence"] != "terminated" {
		t.Fatalf("expected recorded termination: %s", terminated.Body)
	}
}

func TestAdminOpenAPICredentialAndSnapshot(t *testing.T) {
	t.Parallel()
	doc := loadAdminOpenAPI(t)
	server := newAdminContractServer(t)
	keys, err := credentials.NewEphemeralKeyProvider()
	if err != nil {
		t.Fatal(err)
	}
	server.Credentials = credentials.NewStore(server.Store, keys)
	server.CallerKeys = callerkeys.NewAuthority(server.Store)
	server.Tokens["snapshot-reader"] = admin.TokenGrant{
		Subject: "reader", Permissions: map[string]bool{adminv1.PermissionSnapshotRead: true, adminv1.PermissionEntryRead: true, adminv1.PermissionCredentialRead: true, adminv1.PermissionCallerKeyRead: true},
		Namespaces: map[string]bool{"default": true},
	}
	handler := server.Handler()
	const ns = "/admin/v1/namespaces/"
	const credential = ns + "default/credentials/upstream"
	const material = "Zml4dHVyZS11cHN0cmVhbS1zZWNyZXQ="
	const body = `{"material":"` + material + `","metadata":{"owner":"private-fixture-metadata"}}`
	credentialSpec := doc.Paths.Find(ns + "{ns}/credentials/{name}")
	put := adminCall(t, handler, http.MethodPut, credential, body, http.StatusOK)
	get := adminCall(t, handler, http.MethodGet, credential, "", http.StatusOK)
	checkRequest(t, credentialSpec.Put, body, true)
	for i, response := range []*httptest.ResponseRecorder{put, get} {
		op := []*openapi3.Operation{credentialSpec.Put, credentialSpec.Get}[i]
		checkAdminResponse(t, op, response)
		for _, invalid := range []string{
			`{"meta":{}}`, `{"meta":{},"versions":[{"version":"v","status":"active","material":"` + material + `"}]}`,
			`{"meta":{},"versions":[],"material":"` + material + `"}`,
		} {
			if err := adminResponseSchema(t, op, http.StatusOK).VisitJSON(jsonValue(t, invalid)); err == nil {
				t.Errorf("credential schema accepts %s", invalid)
			}
		}
	}
	var credentialMetadata adminv1.Credential
	if err := json.Unmarshal(get.Body.Bytes(), &credentialMetadata); err != nil {
		t.Fatal(err)
	}
	if len(credentialMetadata.Versions) != 1 || credentialMetadata.Versions[0].Masked["owner"] != credentials.RedactedValue {
		t.Fatalf("credential response did not contain masked metadata: %s", get.Body)
	}
	const callerKey = `{"secret":"fixture-caller-key-secret"}`
	adminCall(t, handler, http.MethodPut, ns+"default/caller-keys/demo", callerKey, http.StatusOK)
	adminCall(t, handler, http.MethodPut, ns+"other/credentials/hidden", body, http.StatusOK)
	adminCall(t, handler, http.MethodPut, ns+"default/entries/chat",
		`{"authMode":"public","primaryAuth":{"active":"api-key@builtin","config":{"keys":{"fixture-inline-key":{"subject":"demo"}}}}}`, http.StatusOK)

	const snapshotPath = "/admin/v1/snapshot"
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, snapshotPath, nil)
	req.Header.Set("Authorization", "Bearer snapshot-reader")
	snapshot := httptest.NewRecorder()
	handler.ServeHTTP(snapshot, req)
	if snapshot.Code != http.StatusOK {
		t.Fatalf("snapshot: HTTP %d: %s", snapshot.Code, snapshot.Body)
	}
	op := doc.Paths.Find(snapshotPath).Get
	checkAdminResponse(t, op, snapshot)
	if err := adminResponseSchema(t, op, http.StatusOK).VisitJSON(jsonValue(t, `{"version":"v","redacted":false,"resources":{}}`)); err == nil {
		t.Fatal("snapshot schema accepts a response without resource collections")
	}
	resources := jsonValue(t, snapshot.Body.String()).(map[string]any)["resources"].(map[string]any)
	for _, kind := range []string{"credentials", "callerKeys", "entries"} {
		if len(resources[kind].([]any)) != 1 {
			t.Errorf("snapshot %s did not contain exactly the visible resource", kind)
		}
	}
	for _, result := range []*httptest.ResponseRecorder{put, get, snapshot} {
		for _, forbidden := range []string{material, "fixture-upstream-secret", "private-fixture-metadata", "fixture-caller-key-secret",
			"fixture-inline-key", `"keyHashes"`, `"hash"`, `"salt"`, `"envelope"`, `"material"`, `"hidden"`} {
			if strings.Contains(result.Body.String(), forbidden) {
				t.Errorf("credential metadata or snapshot included %q", forbidden)
			}
		}
	}
}

func TestAdminOpenAPIPluginVersion(t *testing.T) {
	t.Parallel()
	doc := loadAdminOpenAPI(t)
	handler := newAdminContractServer(t).Handler()
	const path = "/admin/v1/namespaces/default/plugins/scorer/versions/v1"
	item := doc.Paths.Find("/admin/v1/namespaces/{ns}/plugins/{name}/versions/{ver}")
	const body = `{"category":"l2_score","carrier":"grpc","implementationId":"fixture","stages":["Score"],"labels":{"owner":"example"}}`
	put := adminCall(t, handler, http.MethodPut, path, body, http.StatusOK)
	checkRequest(t, item.Put, body, true)
	checkRequest(t, item.Put, `{"stages":"Score"}`, false)
	checkAdminResponse(t, item.Put, put)
	get := adminCall(t, handler, http.MethodGet, path, "", http.StatusOK)
	checkAdminResponse(t, item.Get, get)
	spec := jsonValue(t, get.Body.String()).(map[string]any)["spec"].(map[string]any)
	if spec["version"] != "v1" || spec["implementationId"] != "fixture" {
		t.Fatalf("unexpected plugin declaration: %s", get.Body)
	}
	for _, invalid := range []string{`{"stages":"Score"}`, `{"version":"v2"}`} {
		checkAdminResponse(t, item.Put, adminCall(t, handler, http.MethodPut, path, invalid, http.StatusBadRequest))
	}
	// Sparse drafts are accepted; preparation checks run at publish time.
	checkRequest(t, item.Put, `{}`, true)
	draft := adminCall(t, handler, http.MethodPut, strings.Replace(path, "/scorer/", "/draft/", 1), `{}`, http.StatusOK)
	checkAdminResponse(t, item.Put, draft)
	if err := adminResponseSchema(t, item.Get, http.StatusOK).VisitJSON(jsonValue(t, `{"meta":{},"spec":{}}`)); err == nil {
		t.Fatal("plugin response schema accepts missing plugin specification fields")
	}
}

func TestAdminOpenAPIDiscovery(t *testing.T) {
	t.Parallel()
	doc := loadAdminOpenAPI(t)
	server := newAdminContractServer(t)
	server.DiscoveryAuthority = discovery.NewAuthority(server.Store, discovery.Options{})
	handler := server.Handler()
	key := discovery.BindingKey{Namespace: "default", PoolUID: "fixture-pool", BindingID: "binding"}
	if err := server.DiscoveryAuthority.CreateBinding(t.Context(), key, discovery.Definition{Source: "service"}); err != nil {
		t.Fatal(err)
	}
	const base = "/admin/v1/namespaces/default/discovery/bindings"
	const tmpl = "/admin/v1/namespaces/{ns}/discovery/bindings"
	call := func(method, suffix, body string, status int) map[string]any {
		t.Helper()
		path, _ := strings.CutPrefix(suffix, "/binding")
		template := tmpl
		if path != suffix {
			template += "/{bindingId}" + path
		}
		op := doc.Paths.Find(template).GetOperation(method)
		res := adminCall(t, handler, method, base+suffix, body, status)
		if body != "" && status == http.StatusOK {
			checkRequest(t, op, body, true)
		}
		checkAdminResponse(t, op, res)
		return jsonValue(t, res.Body.String()).(map[string]any)
	}
	bindings := call(http.MethodGet, "?poolUid=fixture-pool", "", http.StatusOK)
	if len(bindings["bindings"].([]any)) != 1 {
		t.Fatalf("expected one binding: %v", bindings)
	}
	call(http.MethodGet, "?poolName=missing", "", http.StatusNotFound)
	bindings = call(http.MethodGet, "?poolUid=another-pool&poolName=missing", "", http.StatusOK)
	if len(bindings["bindings"].([]any)) != 0 {
		t.Fatalf("poolUid should take precedence over poolName: %v", bindings)
	}
	const writer = `{"expectedGeneration":"0","writerId":"fixture-writer"}`
	call(http.MethodPut, "/binding/writer", writer, http.StatusOK)
	stale := call(http.MethodPut, "/binding/writer", writer, http.StatusPreconditionFailed)
	if stale["code"] != adminv1.ErrorPreconditionMismatch {
		t.Fatalf("stale writer error: %v", stale)
	}
	const fields = `{"poolUid":"fixture-pool","writerGeneration":"1","inventoryVersion":"1"`
	replacement := doc.Paths.Find(tmpl + "/{bindingId}/endpoints").Put
	for _, invalid := range []string{fields + `}`, fields + `,"endpoints":null}`, strings.Replace(fields, `"1"`, `1`, 1) + `,"endpoints":[]}`} {
		checkRequest(t, replacement, invalid, false)
		call(http.MethodPut, "/binding/endpoints", invalid, http.StatusBadRequest)
	}
	snapshot, err := server.DiscoveryAuthority.Snapshot(t.Context(), key)
	if err != nil || snapshot.Inventory.Version != 0 {
		t.Fatalf("invalid requests updated inventory: %+v (%v)", snapshot.Inventory, err)
	}
	const endpoints = `,"endpoints":[{"id":"replica","generation":"1","address":"http://model.example.test"}]`
	inventory := call(http.MethodPut, "/binding/endpoints", fields+endpoints+`}`, http.StatusOK)
	const claimBody = `{"writerGeneration":"1","requestId":"claim"}`
	call(http.MethodPost, "/binding/observations", claimBody, http.StatusUnprocessableEntity)
	if err := server.DiscoveryAuthority.RegisterRefresh(t.Context(), key, discovery.RefreshRegistration{
		RefreshID: "refresh", InstanceID: "dp", SessionGeneration: "one",
	}); err != nil {
		t.Fatal(err)
	}
	claim := call(http.MethodPost, "/binding/observations", claimBody, http.StatusOK)
	snapshot, err = server.DiscoveryAuthority.Snapshot(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	body := fields + `,"roundId":` + strconv.Quote(claim["roundId"].(string)) + `,"inventoryDigest":`
	call(http.MethodPost, "/binding/observations/ack", body+`"sha256:`+strings.Repeat("0", 64)+`"}`, http.StatusPreconditionFailed)
	ack := call(http.MethodPost, "/binding/observations/ack", body+strconv.Quote(snapshot.Inventory.Digest)+`}`, http.StatusOK)
	if !reflect.DeepEqual(ack["inventory"], inventory) || !reflect.DeepEqual(ack["refreshIds"], []any{"refresh"}) {
		t.Fatalf("wrong acknowledgement inventory or refresh scope: %v", ack)
	}
	if err := server.DiscoveryAuthority.RegisterRefresh(t.Context(), key, discovery.RefreshRegistration{
		RefreshID: "next-refresh", InstanceID: "dp", SessionGeneration: "one",
	}); err != nil {
		t.Fatal(err)
	}
	claim = call(http.MethodPost, "/binding/observations", `{"writerGeneration":"1","requestId":"next-claim"}`, http.StatusOK)
	body = strings.Replace(fields, `"inventoryVersion":"1"`, `"inventoryVersion":"2"`, 1) +
		`,"roundId":` + strconv.Quote(claim["roundId"].(string)) + `,"inventoryDigest":` + strconv.Quote(snapshot.Inventory.Digest)
	ack = call(http.MethodPost, "/binding/observations/ack", body+`,"fullInventory":true`+endpoints+`}`, http.StatusOK)
	if ack["inventory"].(map[string]any)["inventoryVersion"] != "2" || !reflect.DeepEqual(ack["refreshIds"], []any{"next-refresh"}) {
		t.Fatalf("full observation did not update inventory for its frozen refresh set: %v", ack)
	}
}

func TestAdminOpenAPILiveListeners(t *testing.T) {
	t.Parallel()
	doc := loadAdminOpenAPI(t)
	for _, mode := range []string{"merged", "cp"} {
		t.Run(mode, func(t *testing.T) {
			handler, metrics := startAdminCoverageListener(t, mode)
			call := func(t *testing.T, method, path, body string, status int) *httptest.ResponseRecorder {
				t.Helper()
				res := adminCall(t, handler, method, path, body, status)
				if media, _, err := mime.ParseMediaType(res.Header().Get("Content-Type")); err != nil || media != "application/json" {
					t.Fatalf("%s %s did not return JSON: %q", method, path, res.Header().Get("Content-Type"))
				}
				item := doc.Paths.Find(path)
				if item == nil || item.GetOperation(method) == nil {
					t.Fatalf("no operation documented for %s %s", method, path)
				}
				checkAdminResponse(t, item.GetOperation(method), res)
				return res
			}
			const statusPath = "/admin/v1/status"
			const explainPath = "/admin/v1/diagnostics/explain"
			const explainBody = `{"entryId":"chat","path":"/v1/chat/completions","model":"model"}`
			t.Run("status", func(t *testing.T) {
				res := call(t, http.MethodGet, statusPath, "", http.StatusOK)
				status := jsonValue(t, res.Body.String()).(map[string]any)
				if len(status["releaseGroups"].([]any)) != 1 {
					t.Fatalf("expected one live release group: %s", res.Body)
				}
				delete(status, "releaseGroups")
				if err := adminResponseSchema(t, doc.Paths.Find(statusPath).Get, http.StatusOK).VisitJSON(status); err == nil {
					t.Fatal("status schema accepts a missing releaseGroups field")
				}
			})
			if mode == "cp" {
				t.Run("diagnostics", func(t *testing.T) {
					call(t, http.MethodGet, "/admin/v1/diagnostics", "", http.StatusOK)
					call(t, http.MethodGet, "/admin/v1/grpc-status", "", http.StatusNotImplemented)
					call(t, http.MethodPost, explainPath, explainBody, http.StatusServiceUnavailable)
				})
				t.Run("metrics", func(t *testing.T) {
					res := adminCall(t, metrics, http.MethodGet, "/metrics", "", http.StatusOK)
					if media, _, err := mime.ParseMediaType(res.Header().Get("Content-Type")); err != nil || media != "text/plain" {
						t.Fatalf("metrics media type: %q", res.Header().Get("Content-Type"))
					}
					schema := doc.Paths.Find("/metrics").Get.Responses.Status(http.StatusOK).Value.Content.Get("text/plain")
					if schema == nil || schema.Schema == nil {
						t.Fatal("metrics has no plaintext response schema")
					}
					if err := schema.Schema.Value.VisitJSON(res.Body.String()); err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(res.Body.String(), "inferbraid_release_converged") {
						t.Fatalf("unexpected metrics: %s", res.Body)
					}
				})
				return
			}
			t.Run("operational", func(t *testing.T) {
				const session = "/admin/v1/session"
				for _, path := range []string{"/healthz", "/readyz", "/admin/v1/version", "/admin/v1/plugins", session} {
					call(t, http.MethodGet, path, "", http.StatusOK)
				}
				const login = `{"token":"test-token"}`
				item := doc.Paths.Find(session)
				if item.Post == nil || item.Post.RequestBody == nil || item.Post.RequestBody.Value.Required {
					t.Fatal("session creation must document an optional JSON body")
				}
				if err := item.Post.RequestBody.Value.Content.Get("application/json").Schema.Value.VisitJSON(jsonValue(t, login)); err != nil {
					t.Fatalf("session request body: %v", err)
				}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, session, strings.NewReader(login))
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, req)
				if res.Code != http.StatusOK {
					t.Fatalf("Dashboard login: HTTP %d: %s", res.Code, res.Body)
				}
				checkAdminResponse(t, item.Post, res)
				cookies := res.Result().Cookies()
				if len(cookies) != 1 || cookies[0].Name != "inferbraid_admin_session" || !cookies[0].HttpOnly {
					t.Fatal("session creation did not set the documented HttpOnly cookie")
				}
				checkDashboardAdminSession(t, handler, cookies[0])
				req = httptest.NewRequestWithContext(t.Context(), http.MethodDelete, session, nil)
				req.Header.Set("X-InferBraid-UI", "1")
				req.AddCookie(cookies[0])
				res = httptest.NewRecorder()
				handler.ServeHTTP(res, req)
				if res.Code != http.StatusNoContent || res.Body.Len() != 0 {
					t.Fatalf("Dashboard logout: HTTP %d: %s", res.Code, res.Body)
				}
			})
			t.Run("explain", func(t *testing.T) {
				checkRequest(t, doc.Paths.Find(explainPath).Post, explainBody, true)
				checkRequest(t, doc.Paths.Find(explainPath).Post, `{"path":"/"}`, false)
				call(t, http.MethodPost, explainPath, `{"path":"/"}`, http.StatusBadRequest)
				call(t, http.MethodPost, explainPath, explainBody, http.StatusServiceUnavailable)
				var upstreamCalls atomic.Int64
				upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					upstreamCalls.Add(1)
				}))
				t.Cleanup(upstream.Close)
				const ns = "/admin/v1/namespaces/default"
				selections := make([]adminv1.ResourceSelection, 0, 3)
				for _, declaration := range []struct{ path, kind, body string }{
					{"/entries/chat", "entry", `{"authMode":"trusted","listener":"data","host":"chat.example.test","pathPrefix":"/","matchMode":"by_model","protocol":{"active":"openai-chat@builtin"}}`},
					{"/entries/chat/routes/model", "route", `{"operationId":"openai.chat","model":"model","targets":[{"pool":"pool","weight":100}]}`},
					{"/pools/pool", "pool", `{"kind":"self_hosted","upstreamAuth":"none","protocol":{"active":"openai-chat@builtin"},"staticEndpoints":[{"id":"fixture","generation":"1","address":` + strconv.Quote(upstream.URL) + `,"selectable":true}]}`},
				} {
					res := adminCall(t, handler, http.MethodPut, ns+declaration.path, declaration.body, http.StatusOK)
					var resource struct {
						Meta adminv1.ResourceMeta `json:"meta"`
					}
					if err := json.Unmarshal(res.Body.Bytes(), &resource); err != nil {
						t.Fatal(err)
					}
					selections = append(selections, adminv1.ResourceSelection{
						Namespace: resource.Meta.Namespace, Kind: declaration.kind, Name: resource.Meta.Name, Revision: resource.Meta.Revision,
					})
				}
				raw, err := json.Marshal(adminv1.PreviewRequest{RequestID: "explain", Selections: selections})
				if err != nil {
					t.Fatal(err)
				}
				preview := call(t, http.MethodPost, "/admin/v1/releases/preview", string(raw), 200)
				ref := jsonValue(t, preview.Body.String()).(map[string]any)["previewRef"].(string)
				body, err := json.Marshal(adminv1.ReleaseRequest{PreviewRef: ref, RequestID: "explain", Selections: selections})
				if err != nil {
					t.Fatal(err)
				}
				published := call(t, http.MethodPost, "/admin/v1/releases", string(body), http.StatusAccepted)
				revision := jsonValue(t, published.Body.String()).(map[string]any)["candidateRevision"]
				for deadline := time.Now().Add(5 * time.Second); ; {
					res := adminCall(t, handler, http.MethodGet, statusPath, "", http.StatusOK)
					if jsonValue(t, res.Body.String()).(map[string]any)["admittedRevision"] == revision {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("release never admitted: %s", res.Body)
					}
					time.Sleep(10 * time.Millisecond)
				}
				res := call(t, http.MethodPost, explainPath, explainBody, http.StatusOK)
				result := jsonValue(t, res.Body.String()).(map[string]any)
				trace := result["trace"].(map[string]any)
				if result["revision"] != revision || trace["redacted"] != true ||
					len(trace["sideEffects"].([]any)) != 0 || upstreamCalls.Load() != 0 {
					t.Fatalf("unexpected diagnostic or upstream activity: %s (calls=%d)", res.Body, upstreamCalls.Load())
				}
				trace["sideEffects"] = []any{"dial"}
				if err := adminResponseSchema(t, doc.Paths.Find(explainPath).Post, http.StatusOK).VisitJSON(result); err == nil {
					t.Fatal("Explain schema accepts a trace with side effects")
				}
			})
		})
	}
}

func checkDashboardAdminSession(t *testing.T, handler http.Handler, cookie *http.Cookie) {
	t.Helper()
	const path = "/admin/v1/namespaces/default/pools/browser"
	for _, test := range []struct {
		method, header, auth string
		code                 int
	}{
		{http.MethodPut, "", "", http.StatusForbidden},
		{http.MethodGet, "", "", http.StatusNotFound}, // The rejected write did not create a draft.
		{http.MethodPut, "1", "", http.StatusOK},
		{http.MethodGet, "", "", http.StatusOK},
		{http.MethodGet, "1", "Bearer invalid-fixture", http.StatusUnauthorized},
	} {
		req := httptest.NewRequestWithContext(t.Context(), test.method, path, strings.NewReader(`{"kind":"self_hosted"}`))
		req.AddCookie(cookie)
		if test.header != "" {
			req.Header.Set("X-InferBraid-UI", test.header)
		}
		if test.auth != "" {
			req.Header.Set("Authorization", test.auth)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != test.code {
			t.Errorf("%s Dashboard Admin route: HTTP %d, want %d: %s", test.method, rec.Code, test.code, rec.Body)
		}
	}
}

func startAdminCoverageListener(t *testing.T, mode string) (adminHandler, metricsHandler http.Handler) {
	t.Helper()
	dir := t.TempDir()
	adminListener, secondary := testutil.NewLoopbackListener(t), testutil.NewLoopbackListener(t)
	opt := app.ServeOptions{
		Mode: mode, ServiceID: "admin-contract", AdminToken: "test-token", DisableDashboard: true, AllowLoopback: true,
		StoreDSN: "sqlite://" + filepath.Join(dir, "contract.db"), AdminListen: adminListener.Addr().String(),
		Listen: secondary.Addr().String(), ControlListen: secondary.Addr().String(),
	}
	client := &http.Client{Timeout: time.Second, CheckRedirect: rejectAdminTestRedirect}
	t.Cleanup(client.CloseIdleConnections)
	endpoint := adminListener.URL()
	var metricsEndpoint string
	metricsClient := client
	if mode == "cp" {
		metrics := testutil.NewLoopbackListener(t)
		metricsEndpoint = metrics.URL()
		metricsHandler = localAdminHTTPHandler(t, metricsClient, metricsEndpoint)
		opt.MetricsAddr = metrics.Addr().String()
		if err := metrics.Close(); err != nil {
			t.Fatal(err)
		}
		certs := testutil.NewTestCertificates(t)
		opt.TLSCertFile, opt.TLSKeyFile, opt.TLSCAFile = certs.CertPath, certs.KeyPath, certs.CAPath
		opt.WrappingKeyFile = filepath.Join(dir, "wrapping.key")
		if err := os.WriteFile(opt.WrappingKeyFile, []byte(strings.Repeat("1", 32)), 0o600); err != nil {
			t.Fatal(err)
		}
		client = &http.Client{
			Timeout: time.Second, CheckRedirect: rejectAdminTestRedirect,
			Transport: &http.Transport{TLSClientConfig: certs.ClientTLSConfig()},
		}
		t.Cleanup(client.CloseIdleConnections)
		endpoint = "https://" + opt.AdminListen
	}
	for _, listener := range []*testutil.HeldListener{adminListener, secondary} {
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- app.Serve(ctx, opt) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	waitForAdminCoverageListener(t, client, endpoint+"/readyz")
	if metricsEndpoint != "" {
		waitForAdminCoverageListener(t, metricsClient, metricsEndpoint+"/metrics")
	}
	return localAdminHTTPHandler(t, client, endpoint), metricsHandler
}

func waitForAdminCoverageListener(t *testing.T, client *http.Client, address string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer test-token")
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Admin listener not ready: response=%v error=%v", resp, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func localAdminHTTPHandler(t *testing.T, client *http.Client, endpoint string) http.Handler {
	t.Helper()
	base, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	if !net.ParseIP(base.Hostname()).IsLoopback() {
		t.Fatalf("test endpoint is not a loopback listener: %q", endpoint)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Copy only the path and query; requests cannot change the loopback destination.
		target := url.URL{Scheme: base.Scheme, Host: base.Host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req.Header = r.Header.Clone()
		if r.ContentLength > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := client.Do(req) //nolint:gosec // The URL host is the test's validated loopback listener; redirects are disabled.
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		maps.Copy(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		if _, err := io.Copy(w, resp.Body); err != nil {
			t.Error(err)
		}
	})
}

func rejectAdminTestRedirect(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}

func TestAdminOpenAPIPreviewPlanProjection(t *testing.T) {
	t.Parallel()
	doc := loadAdminOpenAPI(t)
	const path = "/admin/v1/releases/preview"
	op := doc.Paths.Find(path).Post
	response := adminCall(t, newAdminContractServer(t).Handler(), http.MethodPost, path, `{"selections":[]}`, http.StatusOK)
	checkAdminResponse(t, op, response)
	plan := adminResponseSchema(t, op, http.StatusOK).Properties["plan"]
	if plan == nil || plan.Ref != "#/components/schemas/ExecutionPlanV1" {
		t.Fatal("preview.plan must reference the OpenAPI 3.0 projection of the plan/v1 wire schema")
	}
	const canonicalPath = "../../api/plan/v1/plan.schema.json"
	source := jsonValue(t, readText(t, canonicalPath)).(map[string]any)
	components := map[string]any{"ExecutionPlanV1": source}
	for name, definition := range source["$defs"].(map[string]any) {
		components[planComponentName(name)] = definition
	}
	delete(source, "$defs")
	delete(source, "$schema")
	for name, definition := range components {
		projection := doc.Components.Schemas[name]
		if projection == nil {
			t.Errorf("missing projected plan component %s", name)
			continue
		}
		wire, err := json.Marshal(projectPlanSchema(definition))
		if err != nil {
			t.Fatal(err)
		}
		var expected openapi3.Schema
		if err := json.Unmarshal(wire, &expected); err != nil {
			t.Fatalf("load expected projection %s: %v", name, err)
		}
		if schemaJSON(t, &expected) != schemaJSON(t, projection.Value) {
			t.Errorf("OpenAPI component %s differs from the canonical plan schema projection\nwant: %s\n got: %s",
				name, schemaJSON(t, &expected), schemaJSON(t, projection.Value))
		}
	}
	canonical := loadJSONSchema(t, canonicalPath)
	fixture := readText(t, "testdata/static-chat/plan.json")
	for _, raw := range []string{
		fixture,
		strings.Replace(fixture, `"plan/v1"`, `"unknown/v1"`, 1),
		strings.Replace(fixture, `"mountId":`, `"unknownMountId":`, 1),
		`{}`,
	} {
		value := jsonValue(t, raw)
		if got, want := plan.Value.VisitJSON(value), canonical.Validate(value); (got == nil) != (want == nil) {
			t.Errorf("OpenAPI validator = %v; authoritative plan validator = %v", got, want)
		}
	}
	value := jsonValue(t, fixture)
	stage := value.(map[string]any)["stages"].([]any)[0].(map[string]any)
	// A plan mount's config belongs to its plugin, not to the transport;
	// even explicit null or arrays containing null must survive the projection.
	for _, config := range []any{nil, true, []any{nil}, map[string]any{"nested": nil}} {
		stage["config"] = config
		if err := canonical.Validate(value); err != nil {
			t.Fatalf("canonical schema rejected config %#v: %v", config, err)
		}
		if err := plan.Value.VisitJSON(value); err != nil {
			t.Errorf("OpenAPI schema rejected config %#v: %v", config, err)
		}
	}
}

func planComponentName(definition string) string {
	return "ExecutionPlanV1" + strings.ToUpper(definition[:1]) + definition[1:]
}

// Keep the translation small and explicit: the live plan schema currently
// uses only these constructs that are not directly portable to OpenAPI 3.0.
func projectPlanSchema(value any) any {
	node, ok := value.(map[string]any)
	if !ok {
		return value
	}
	out := make(map[string]any, len(node))
	if _, annotationOnly := node["description"]; annotationOnly && len(node) == 1 {
		out["anyOf"] = []any{map[string]any{"type": "object", "nullable": true}, map[string]any{}}
	}
	for key, child := range node {
		switch key {
		case "$ref":
			ref := map[string]any{"$ref": "#/components/schemas/" + planComponentName(strings.TrimPrefix(child.(string), "#/$defs/"))}
			if len(node) == 1 {
				return ref
			}
			out["allOf"] = []any{ref}
		case "const":
			out["type"] = "string"
			out["enum"] = []any{child}
		case "enum":
			out["type"] = "string" // All current enum values are strings.
			out[key] = child
		case "contentEncoding":
			// A JSON Schema annotation, not an OpenAPI format assertion.
			out["x-json-schema-content-encoding"] = child
		default:
			out[key] = projectPlanSchema(child)
		}
	}
	return out
}

func schemaJSON(t *testing.T, schema *openapi3.Schema) string {
	t.Helper()
	wire, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	return string(wire)
}

func checkRequest(t *testing.T, op *openapi3.Operation, raw string, valid bool) {
	t.Helper()
	err := requestSchema(t, op).VisitJSON(jsonValue(t, raw))
	if (err == nil) != valid {
		t.Errorf("request schema validation of %s: %v (valid=%t)", raw, err, valid)
	}
}
