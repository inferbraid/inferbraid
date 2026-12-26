package contracts_test

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
)

// backendOperation is one operation from design section 4.2. The five groups
// are enumerated explicitly so an undocumented or unimplemented endpoint cannot
// pass silently by disappearing from both the spec and the route inventory.
type backendOperation struct {
	group         string
	method        string
	path          string
	permission    string
	successStatus int
	successSchema string
	requestSchema string
	responses     []int
	query         []string
}

func designSection42Operations() ([]string, []backendOperation) {
	groups := []string{
		"plugin catalog metadata",
		"upstream diagnostics probe",
		"release history",
		"revocation snapshot",
		"telemetry read-only queries",
	}
	telemetryResponses := []int{200, 400, 403, 503}
	operations := []backendOperation{
		{
			group: groups[0], method: http.MethodGet, path: "/admin/v1/plugins",
			successStatus: http.StatusOK, responses: []int{200},
		},
		{
			group: groups[1], method: http.MethodPost,
			path:          "/admin/v1/namespaces/{ns}/diagnostics/probe-upstream",
			permission:    adminv1.PermissionDiagnosticsProbe,
			successStatus: http.StatusOK, successSchema: "ProbeUpstreamResponse",
			requestSchema: "ProbeUpstreamRequest",
			responses:     []int{200, 400, 403, 429, 503},
		},
		{
			group: groups[2], method: http.MethodGet, path: "/admin/v1/releases",
			permission:    adminv1.PermissionReleaseRead,
			successStatus: http.StatusOK, successSchema: "ReleaseHistoryList",
			responses: []int{200, 403, 503},
			query:     []string{"releaseGroup", "limit", "cursor"},
		},
		{
			group: groups[3], method: http.MethodGet, path: "/admin/v1/revocations",
			permission:    adminv1.PermissionRevocationRead,
			successStatus: http.StatusOK, successSchema: "RevocationList",
			responses: []int{200, 403, 503},
			query:     []string{"releaseGroup"},
		},
		{
			group: groups[4], method: http.MethodGet, path: "/admin/v1/telemetry/status",
			permission:    adminv1.PermissionTelemetryRead,
			successStatus: http.StatusOK, successSchema: "TelemetryStatus",
			responses: []int{200},
		},
		{
			group: groups[4], method: http.MethodGet, path: "/admin/v1/telemetry/overview",
			permission:    adminv1.PermissionTelemetryRead,
			successStatus: http.StatusOK, successSchema: "TelemetryOverview",
			responses: telemetryResponses,
			query:     []string{"from", "to", "namespace", "releaseGroup"},
		},
		{
			group: groups[4], method: http.MethodGet, path: "/admin/v1/telemetry/executions",
			permission:    adminv1.PermissionTelemetryLogsRead,
			successStatus: http.StatusOK, successSchema: "ExecutionPage",
			responses: telemetryResponses,
			query:     []string{"namespace", "releaseGroup", "requestId", "attemptId"},
		},
		{
			group: groups[4], method: http.MethodGet, path: "/admin/v1/telemetry/logs",
			permission:    adminv1.PermissionTelemetryLogsRead,
			successStatus: http.StatusOK, successSchema: "TelemetryLogPage",
			responses: telemetryResponses,
			query: []string{"from", "to", "namespace", "releaseGroup", "routeKey", "poolId", "subject",
				"operationId", "statusClass", "requestId", "limit", "cursor"},
		},
		{
			group: groups[4], method: http.MethodGet, path: "/admin/v1/telemetry/caller-keys/stats",
			permission:    adminv1.PermissionTelemetryRead,
			successStatus: http.StatusOK, successSchema: "TelemetryCallerKeyStats",
			responses: telemetryResponses,
			query:     []string{"namespace", "releaseGroup", "window"},
		},
	}
	return groups, operations
}

func adminRouteInventory(t *testing.T) map[string]bool {
	t.Helper()
	source, err := parser.ParseFile(token.NewFileSet(), "../../internal/control/admin/server.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{}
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
			if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") || len(call.Args) == 0 {
				return true
			}
			pattern, ok := call.Args[0].(*ast.BasicLit)
			if !ok || pattern.Kind != token.STRING {
				t.Fatal("Admin registration is not a literal HTTP pattern")
			}
			route, err := strconv.Unquote(pattern.Value)
			if err != nil {
				t.Fatal(err)
			}
			routes[route] = true
			return true
		})
	}
	return routes
}

func operationPermission(op *openapi3.Operation) string {
	value, _ := op.Extensions["x-inferbraid-permission"].(string)
	return value
}

func TestDesignSection42EndpointGroupsAreImplementedAndDocumented(t *testing.T) {
	t.Parallel()
	doc := loadAdminOpenAPI(t)
	routes := adminRouteInventory(t)
	groups, operations := designSection42Operations()
	if len(groups) != 5 || len(operations) != 9 {
		t.Fatalf("design section 4.2 enumeration changed: %d groups, %d operations", len(groups), len(operations))
	}
	seenGroups := map[string]bool{}
	var telemetryPaths []string
	for _, want := range operations {
		t.Run(want.method+" "+want.path, func(t *testing.T) {
			seenGroups[want.group] = true
			item := doc.Paths.Find(want.path)
			if item == nil {
				t.Fatalf("missing documented path %s", want.path)
			}
			op := item.GetOperation(want.method)
			if op == nil {
				t.Fatalf("missing documented operation %s %s", want.method, want.path)
			}
			if got := operationPermission(op); got != want.permission {
				t.Errorf("x-inferbraid-permission = %q, want api/admin/v1 constant %q", got, want.permission)
			}
			if !routes[want.method+" "+want.path] {
				t.Errorf("live Admin ServeMux has no route for %s %s", want.method, want.path)
			}
			checkAdminOperationSecurity(t, doc, want.path, want.method, op)
			for _, status := range want.responses {
				res := op.Responses.Status(status)
				if res == nil {
					t.Errorf("no documented %d response", status)
					continue
				}
				if status != want.successStatus && res.Value.Content.Get("application/json") == nil {
					t.Errorf("documented %d response has no JSON error schema", status)
				}
			}
			res := op.Responses.Status(want.successStatus)
			if res == nil || res.Value.Content.Get("application/json") == nil {
				t.Fatalf("no documented JSON %d response", want.successStatus)
			}
			if want.successSchema != "" {
				if got := res.Value.Content.Get("application/json").Schema.Ref; got != "#/components/schemas/"+want.successSchema {
					t.Errorf("success schema = %q, want %s", got, want.successSchema)
				}
			}
			if want.requestSchema != "" {
				if got := requestSchemaRef(op); got != "#/components/schemas/"+want.requestSchema {
					t.Errorf("request schema = %q, want %s", got, want.requestSchema)
				}
			}
			gotQuery := make([]string, 0, len(op.Parameters))
			for _, param := range op.Parameters {
				if param.Value != nil && param.Value.In == "query" {
					gotQuery = append(gotQuery, param.Value.Name)
				}
			}
			sort.Strings(gotQuery)
			wantQuery := append([]string(nil), want.query...)
			sort.Strings(wantQuery)
			if !slices.Equal(gotQuery, wantQuery) {
				t.Errorf("GET query parameters = %v, want %v", gotQuery, wantQuery)
			}
			if want.path == "/admin/v1/namespaces/{ns}/diagnostics/probe-upstream" {
				found := false
				for _, param := range append(append([]*openapi3.ParameterRef(nil), item.Parameters...), op.Parameters...) {
					if strings.Contains(param.Ref, "#/components/parameters/Namespace") {
						found = true
					}
				}
				if !found {
					t.Error("probe-upstream does not declare the namespace path parameter")
				}
			}
		})
		if want.group == groups[4] {
			telemetryPaths = append(telemetryPaths, want.method+" "+want.path)
		}
	}
	for _, group := range groups {
		if !seenGroups[group] {
			t.Errorf("design section 4.2 group %q has no operations", group)
		}
	}
	// No extra documented or live telemetry operations may appear outside the
	// five explicitly enumerated read-only queries.
	var documented, live []string
	for path, item := range doc.Paths.Map() {
		if strings.HasPrefix(path, "/admin/v1/telemetry/") {
			for method := range item.Operations() {
				documented = append(documented, method+" "+path)
			}
		}
	}
	for route := range routes {
		if strings.Contains(route, "/admin/v1/telemetry/") {
			live = append(live, route)
		}
	}
	sort.Strings(telemetryPaths)
	sort.Strings(documented)
	sort.Strings(live)
	if !slices.Equal(documented, telemetryPaths) || !slices.Equal(live, telemetryPaths) {
		t.Errorf("telemetry operations documented=%v live=%v, want=%v", documented, live, telemetryPaths)
	}
}

func requestSchemaRef(op *openapi3.Operation) string {
	if op.RequestBody == nil || op.RequestBody.Value == nil {
		return ""
	}
	media := op.RequestBody.Value.Content.Get("application/json")
	if media == nil || media.Schema == nil {
		return ""
	}
	return media.Schema.Ref
}

type backendCoordinator struct{ snapshot release.Snapshot }

func (c backendCoordinator) Snapshot() release.Snapshot { return c.snapshot }

func TestDesignSection42LiveAdminOperations(t *testing.T) {
	t.Parallel()
	doc := loadAdminOpenAPI(t)
	server := newAdminContractServer(t)
	telStore, err := telemetry.OpenSQLite(telemetry.SQLiteOptions{Path: filepath.Join(t.TempDir(), "contract-telemetry.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = telStore.Close(context.Background()) })
	now := time.Now().UTC()
	tokens := int64(6)
	rows := []telemetry.RequestLogRow{
		{TSUnixMs: now.Add(-time.Hour).UnixMilli(), RequestID: "req-1", Namespace: "default", ReleaseGroup: "group-a",
			Subject: "caller-1", RouteKey: "model-a", OperationID: "openai.chat", PoolID: "pool-a",
			StatusCode: 200, Result: "completed", DurationMs: 20, TTFTMs: 4,
			UsageAvailability: "reported", TotalTokens: &tokens},
		{TSUnixMs: now.Add(-2 * time.Hour).UnixMilli(), RequestID: "req-2", Namespace: "default", ReleaseGroup: "group-a",
			Subject: "caller-1", StatusCode: 503, Result: "failed", FailureKind: "upstream_failed", DurationMs: 90},
		{TSUnixMs: now.Add(-time.Hour).UnixMilli(), RequestID: "req-3", Namespace: "default", ReleaseGroup: "group-b",
			Subject: "caller-2", StatusCode: 200},
	}
	if err := telStore.InsertBatch(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	server.TelemetryStore = telStore
	server.Revocations = controlrev.NewAuthority(server.Store)
	committed := now.Add(-time.Hour)
	server.Coordinator = backendCoordinator{snapshot: release.Snapshot{
		ReleaseGroup: "group-a",
		Releases: map[string]release.ReleaseRecord{
			"rel-1": {ReleaseID: "rel-1", ReleaseGroup: "group-a", Status: release.StatusCommitted,
				BaseRevision: "base-1", CandidateRevision: "candidate-1", PlanDigest: "sha256:one", CommittedAt: &committed},
			"rel-2": {ReleaseID: "rel-2", ReleaseGroup: "group-a", Status: release.StatusCommitted,
				BaseRevision: "candidate-1", CandidateRevision: "candidate-2", PlanDigest: "sha256:two",
				CommittedAt: &committed},
		},
	}}
	server.ProbeHTTP = transport.NewHTTPClientWithOptions(transport.Options{
		RequestTimeout: 5 * time.Second, AllowLoopback: true,
	})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o"},{"id":"gpt-4o-mini"}]}`))
	}))
	t.Cleanup(upstream.Close)
	handler := server.Handler()

	call := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		op := adminOperationForPath(t, doc, method, path)
		res := adminCall(t, handler, method, path, body, status)
		checkAdminResponse(t, op, res)
		return res
	}
	// Telemetry status, overview, logs and caller-key stats.
	status := call(http.MethodGet, "/admin/v1/telemetry/status", "", http.StatusOK)
	var telStatus telemetry.Status
	if err := json.Unmarshal(status.Body.Bytes(), &telStatus); err != nil || !telStatus.Enabled || telStatus.Driver != "sqlite" {
		t.Fatalf("telemetry status = %s (%v)", status.Body.String(), err)
	}
	window := "?from=" + urlQuery(now.Add(-6*time.Hour).Format(time.RFC3339)) +
		"&to=" + urlQuery(now.Add(time.Hour).Format(time.RFC3339)) + "&namespace=default&releaseGroup=group-a"
	overview := call(http.MethodGet, "/admin/v1/telemetry/overview"+window, "", http.StatusOK)
	var overviewResult telemetry.OverviewResult
	if err := json.Unmarshal(overview.Body.Bytes(), &overviewResult); err != nil ||
		overviewResult.Summary.TotalRequests != 2 || overviewResult.Latency == nil {
		t.Fatalf("overview = %s (%v)", overview.Body.String(), err)
	}
	logsQuery := "/admin/v1/telemetry/logs" + window +
		"&routeKey=model-a&poolId=pool-a&subject=caller-1&operationId=openai.chat&statusClass=2xx&requestId=req-1&limit=1"
	logs := call(http.MethodGet, logsQuery, "", http.StatusOK)
	var page telemetry.LogPage
	if err := json.Unmarshal(logs.Body.Bytes(), &page); err != nil {
		t.Fatalf("live log page does not decode as telemetry.LogPage: %v (%s)", err, logs.Body.String())
	}
	if len(page.Items) != 1 || page.Items[0].RequestID != "req-1" {
		t.Fatalf("filtered log page = %s", logs.Body.String())
	}
	pagedLogs := call(http.MethodGet, "/admin/v1/telemetry/logs"+window+"&limit=1", "", http.StatusOK)
	var paged telemetry.LogPage
	if err := json.Unmarshal(pagedLogs.Body.Bytes(), &paged); err != nil || paged.NextCursor <= 0 {
		t.Fatalf("expected a live integer nextCursor: %s (%v)", pagedLogs.Body.String(), err)
	}
	checkNextCursorType(t, doc, "/admin/v1/telemetry/logs", http.MethodGet, pagedLogs.Body.String(), "integer", "int64")
	stats := call(http.MethodGet,
		"/admin/v1/telemetry/caller-keys/stats?namespace=default&releaseGroup=group-a&window=7d", "", http.StatusOK)
	var keyStats adminv1.TelemetryCallerKeyStats
	if err := json.Unmarshal(stats.Body.Bytes(), &keyStats); err != nil || keyStats.Window != "7d" ||
		len(keyStats.Items) != 1 || keyStats.Items[0].Subject != "caller-1" {
		t.Fatalf("caller key stats = %s (%v)", stats.Body.String(), err)
	}

	// Release history, revocation snapshot and the control-plane probe.
	history := call(http.MethodGet, "/admin/v1/releases?releaseGroup=group-a&limit=1", "", http.StatusOK)
	var historyList adminv1.ReleaseHistoryList
	if err := json.Unmarshal(history.Body.Bytes(), &historyList); err != nil {
		t.Fatalf("live release history does not decode as adminv1.ReleaseHistoryList: %v (%s)", err, history.Body.String())
	}
	if len(historyList.Items) != 1 || historyList.NextCursor == "" {
		t.Fatalf("expected one release and a string nextCursor: %s", history.Body.String())
	}
	checkNextCursorType(t, doc, "/admin/v1/releases", http.MethodGet, history.Body.String(), "string", "")
	page2 := call(http.MethodGet, "/admin/v1/releases?releaseGroup=group-a&limit=1&cursor="+urlQuery(historyList.NextCursor),
		"", http.StatusOK)
	if !strings.Contains(page2.Body.String(), "rel-1") && !strings.Contains(page2.Body.String(), "rel-2") {
		t.Fatalf("cursor page = %s", page2.Body.String())
	}

	revocationBody := `{"requestId":"contract-revoke","releaseGroup":"group-a","kind":"credential","versionId":"default/upstream@v1"}`
	call(http.MethodPost, "/admin/v1/revocations", revocationBody, http.StatusAccepted)
	revocations := call(http.MethodGet, "/admin/v1/revocations?releaseGroup=group-a", "", http.StatusOK)
	var revList adminv1.RevocationList
	if err := json.Unmarshal(revocations.Body.Bytes(), &revList); err != nil || revList.Watermark != 1 ||
		len(revList.Records) != 1 || revList.Records[0].VersionID != "default/upstream@v1" {
		t.Fatalf("revocation snapshot = %s (%v)", revocations.Body.String(), err)
	}
	probeBody, err := json.Marshal(adminv1.ProbeUpstreamRequest{
		Kind: "self_hosted", Endpoint: upstream.URL, ProbePath: "/v1/models", TimeoutMs: 2000,
	})
	if err != nil {
		t.Fatal(err)
	}
	probeOp := doc.Paths.Find("/admin/v1/namespaces/{ns}/diagnostics/probe-upstream").Post
	checkRequest(t, probeOp, string(probeBody), true)
	probe := call(http.MethodPost, "/admin/v1/namespaces/default/diagnostics/probe-upstream", string(probeBody), http.StatusOK)
	var probeResult adminv1.ProbeUpstreamResponse
	if err := json.Unmarshal(probe.Body.Bytes(), &probeResult); err != nil || !probeResult.OK ||
		probeResult.ProbeOrigin != "control-plane" || probeResult.ModelCount != 2 {
		t.Fatalf("probe result = %s (%v)", probe.Body.String(), err)
	}
	call(http.MethodGet, "/admin/v1/plugins", "", http.StatusOK)

	// Documented error responses are reachable with live handlers.
	server.Tokens["backend-minimal"] = admin.TokenGrant{
		Subject:     "minimal",
		Permissions: map[string]bool{adminv1.PermissionReleaseRead: true},
	}
	_, operations := designSection42Operations()
	for _, want := range operations {
		if want.permission == "" || want.permission == adminv1.PermissionReleaseRead {
			continue // The minimal token only holds releases.read.
		}
		path := strings.Replace(want.path, "{ns}", "default", 1)
		switch want.path {
		case "/admin/v1/releases", "/admin/v1/revocations":
			path += "?releaseGroup=group-a" // Keep the configured coordinator group in scope.
		}
		body := ""
		if want.method == http.MethodPost {
			body = `{}`
		}
		res := backendCallWithToken(t, handler, want.method, path, "backend-minimal", body, http.StatusForbidden)
		if op := doc.Paths.Find(want.path).GetOperation(want.method); op.Responses.Status(http.StatusForbidden) != nil {
			checkAdminResponse(t, op, res)
		}
	}
	call(http.MethodGet, "/admin/v1/telemetry/overview?from=not-a-time", "", http.StatusBadRequest)
	call(http.MethodGet, "/admin/v1/telemetry/logs?limit=0", "", http.StatusBadRequest)
	call(http.MethodGet, "/admin/v1/telemetry/caller-keys/stats?window=1y", "", http.StatusBadRequest)
	call(http.MethodPost, "/admin/v1/namespaces/default/diagnostics/probe-upstream", `{`, http.StatusBadRequest)

	disabled := newAdminContractServer(t).Handler()
	disabledStatus := backendCallWithToken(t, disabled, http.MethodGet, "/admin/v1/telemetry/status", "test-token", "", http.StatusOK)
	var disabledBody telemetry.Status
	if err := json.Unmarshal(disabledStatus.Body.Bytes(), &disabledBody); err != nil ||
		disabledBody.Enabled || disabledBody.Reason != "telemetry_disabled" {
		t.Fatalf("disabled telemetry status = %s (%v)", disabledStatus.Body.String(), err)
	}
	checkAdminResponse(t, doc.Paths.Find("/admin/v1/telemetry/status").Get, disabledStatus)
	for _, path := range []string{
		"/admin/v1/telemetry/overview", "/admin/v1/telemetry/logs", "/admin/v1/telemetry/caller-keys/stats",
		"/admin/v1/releases",
	} {
		res := backendCallWithToken(t, disabled, http.MethodGet, path, "test-token", "", http.StatusServiceUnavailable)
		checkAdminResponse(t, doc.Paths.Find(path).Get, res)
	}
}

func checkNextCursorType(
	t *testing.T, doc *openapi3.T, path, method, body, wantType, wantFormat string,
) {
	t.Helper()
	schema := adminResponseSchema(t, doc.Paths.Find(path).GetOperation(method), http.StatusOK)
	cursor := schema.Properties["nextCursor"]
	if cursor == nil || cursor.Value == nil || cursor.Value.Type == nil || !cursor.Value.Type.Is(wantType) ||
		cursor.Value.Format != wantFormat {
		t.Fatalf("%s nextCursor schema is not %s/%s: %#v", path, wantType, wantFormat, cursor)
	}
	value := jsonValue(t, body).(map[string]any)["nextCursor"]
	if value == nil {
		t.Fatalf("%s live response has no nextCursor: %s", path, body)
	}
	switch wantType {
	case "integer":
		switch value.(type) {
		case float64, json.Number:
		default:
			t.Errorf("%s live nextCursor = %T, want a JSON number", path, value)
		}
	case "string":
		if _, ok := value.(string); !ok {
			t.Errorf("%s live nextCursor = %T, want a JSON string", path, value)
		}
	}
}

func backendCallWithToken(
	t *testing.T, handler http.Handler, method, path, authToken, body string, status int,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+authToken)
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != status {
		t.Fatalf("%s %s: HTTP %d, want %d; body=%s", method, path, res.Code, status, res.Body)
	}
	return res
}

func urlQuery(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "+", "%2B"), ":", "%3A")
}

// adminOperationForPath resolves a concrete Admin request path (with optional
// query) to its templated OpenAPI operation.
func adminOperationForPath(t *testing.T, doc *openapi3.T, method, path string) *openapi3.Operation {
	t.Helper()
	clean, _, _ := strings.Cut(path, "?")
	if item := doc.Paths.Find(clean); item != nil {
		if op := item.GetOperation(method); op != nil {
			return op
		}
	}
	segments := strings.Split(clean, "/")
	for template, item := range doc.Paths.Map() {
		parts := strings.Split(template, "/")
		if len(parts) != len(segments) {
			continue
		}
		matched := true
		for i, part := range parts {
			if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
				continue
			}
			if part != segments[i] {
				matched = false
				break
			}
		}
		if matched {
			if op := item.GetOperation(method); op != nil {
				return op
			}
		}
	}
	t.Fatalf("no documented operation for %s %s", method, path)
	return nil
}
