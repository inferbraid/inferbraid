package contracts_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/santhosh-tekuri/jsonschema/v6"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

func TestAdminOpenAPILiveDeclarationAndPreview(t *testing.T) {
	t.Parallel()
	api := loadAdminOpenAPI(t)
	server := newAdminContractServer(t)
	server.StrictEntryAuth = true
	handler := server.Handler()

	const ns = "/admin/v1/namespaces/"
	for _, tt := range []struct {
		template string
		path     string
		body     string
	}{
		{ns + "{ns}/entries/{id}", ns + "default/entries/chat",
			`{"authMode":"trusted","listener":"data","host":"chat.example.test","pathPrefix":"/","matchMode":"by_model","protocol":{"active":"openai-chat@builtin"}}`},
		{ns + "{ns}/entries/{id}/routes/{key}", ns + "default/entries/chat/routes/mock",
			`{"model":"mock","operationId":"openai.chat","targets":[{"pool":"pool","weight":100}]}`},
		{ns + "{ns}/pools/{name}", ns + "default/pools/pool",
			`{"kind":"self_hosted","protocol":{"active":"openai-chat@builtin"},"staticEndpoints":[{"id":"mock","generation":"1","address":"https://upstream.example.test","selectable":true}]}`},
	} {
		path := api.Paths.Find(tt.template)
		if path == nil || path.Put == nil || path.Get == nil {
			t.Fatalf("missing declaration operation for %s", tt.template)
		}
		write := requestSchema(t, path.Put)
		if err := write.VisitJSON(jsonValue(t, tt.body)); err != nil {
			t.Fatalf("valid write %s: %v", tt.path, err)
		}
		for _, method := range []string{http.MethodPut, http.MethodGet} {
			res := adminCall(t, handler, method, tt.path, tt.body, http.StatusOK)
			checkAdminResponse(t, path.GetOperation(method), res)
		}
	}

	entry := api.Paths.Find(ns + "{ns}/entries/{id}")
	for _, invalid := range []string{
		`{}`, `{"authMode":"arbitrary"}`, `{"authMode":"public"}`,
		`{"authMode":"trusted","authPipeline":[{"active":"api-key@builtin"}]}`,
	} {
		if err := requestSchema(t, entry.Put).VisitJSON(jsonValue(t, invalid)); err == nil {
			t.Errorf("Entry request schema accepts %s", invalid)
		}
		res := adminCall(t, handler, http.MethodPut, ns+"default/entries/invalid", invalid, http.StatusBadRequest)
		checkAdminResponse(t, entry.Put, res)
	}

	const previewPath = "/admin/v1/releases/preview"
	preview := api.Paths.Find(previewPath).Post
	const emptyPreview = `{"releaseGroup":"default","selections":[]}`
	if err := requestSchema(t, preview).VisitJSON(jsonValue(t, emptyPreview)); err != nil {
		t.Fatalf("preview request: %v", err)
	}
	res := adminCall(t, handler, http.MethodPost, previewPath, emptyPreview, http.StatusOK)
	checkAdminResponse(t, preview, res)
	data := jsonValue(t, res.Body.String()).(map[string]any)
	schema := loadJSONSchema(t, "../../api/plan/v1/plan.schema.json")
	if err := schema.Validate(data["plan"]); err != nil {
		t.Fatalf("compiled preview plan: %v", err)
	}
}

func TestAdminOpenAPIExternalPoolTopology(t *testing.T) {
	t.Parallel()
	api := loadAdminOpenAPI(t)
	handler := newAdminContractServer(t).Handler()
	op := api.Paths.Find("/admin/v1/namespaces/{ns}/pools/{name}").Put
	schema := requestSchema(t, op)
	const endpoint = `{"id":"one","address":"https://upstream.example.test/path"}`
	const prefix = `{"kind":"external","staticEndpoints":[` + endpoint + `]`
	for i, tt := range []struct {
		body string
		code int
	}{
		{prefix + `,"l2Pipeline":{"score":[]}}`, http.StatusOK},
		{prefix + `,"discovery":null}`, http.StatusOK},
		{strings.Replace(prefix, "upstream.example.test", "[2001:db8::1]:8443", 1) + `}`, http.StatusOK},
		{`{"kind":"external","staticEndpoints":[]}`, http.StatusBadRequest},
		{`{"kind":"external","staticEndpoints":[` + endpoint + `,` + endpoint + `]}`, http.StatusBadRequest},
		{`{"kind":"external","staticEndpoints":[{"address":"https://upstream.example.test"}]}`, http.StatusBadRequest},
		{strings.Replace(prefix, "https://", "http://", 1) + `}`, http.StatusBadRequest},
		{strings.Replace(prefix, "upstream.example.test", ":443", 1) + `}`, http.StatusBadRequest},
		{strings.Replace(prefix, "upstream.example.test", "username@upstream.example.test", 1) + `}`, http.StatusBadRequest},
		{strings.Replace(prefix, "/path", "/path?test=1", 1) + `}`, http.StatusBadRequest},
		{strings.Replace(prefix, "/path", "/path#test", 1) + `}`, http.StatusBadRequest},
		{prefix + `,"discovery":{}}`, http.StatusBadRequest},
		{prefix + `,"l2Pipeline":{"score":[{"active":"score@builtin"}]}}`, http.StatusBadRequest},
	} {
		if err := schema.VisitJSON(jsonValue(t, tt.body)); (err == nil) != (tt.code == http.StatusOK) {
			t.Errorf("external pool validation for %s: %v, want HTTP %d", tt.body, err, tt.code)
		}
		path := "/admin/v1/namespaces/default/pools/pool-" + strconv.Itoa(i)
		checkAdminResponse(t, op, adminCall(t, handler, http.MethodPut, path, tt.body, tt.code))
	}
}

func TestAdminOpenAPIReleaseGroupStatus(t *testing.T) {
	t.Parallel()
	api := loadAdminOpenAPI(t)
	const path = "/admin/v1/release-groups/"
	item := api.Paths.Find(path + "{group}/status")
	if item == nil || item.Get == nil {
		t.Fatal("release group status has no OpenAPI operation")
	}
	server := newAdminContractServer(t)
	handler := server.Handler()
	checkAdminResponse(t, item.Get, adminCall(t, handler, http.MethodGet, path+"test/status", "", http.StatusNotFound))
	coordinator, err := release.OpenCoordinator(t.Context(), "test", server.Store, []string{"sync/v1"})
	if err != nil {
		t.Fatal(err)
	}
	server.Coordinator = coordinator
	checkAdminResponse(t, item.Get, adminCall(t, handler, http.MethodGet, path+"other/status", "", http.StatusNotFound))
	checkAdminResponse(t, item.Get, adminCall(t, handler, http.MethodGet, path+"test/status", "", http.StatusOK))
	_, err = coordinator.BeginRelease(t.Context(), release.ReleaseRequest{
		ReleaseID: "test-release", CandidateRevision: "revision-1", PlanDigest: "test-digest",
		WarmDeadline: time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	res := adminCall(t, handler, http.MethodGet, path+"test/status", "", http.StatusOK)
	checkAdminResponse(t, item.Get, res)
	value := jsonValue(t, res.Body.String()).(map[string]any)
	if value["releaseGroup"] != "test" || value["committedRevision"] != "revision-1" ||
		value["committedPlanDigest"] != "test-digest" {
		t.Fatalf("unexpected status snapshot: %s", res.Body)
	}
}

func TestAdminOpenAPIRevocation(t *testing.T) {
	t.Parallel()
	const path = "/admin/v1/revocations"
	api := loadAdminOpenAPI(t)
	server := newAdminContractServer(t)
	server.Revocations = revocations.NewAuthority(server.Store)
	operation := api.Paths.Find(path).Post
	const body = `{"requestId":"retire-scorer","kind":"plugin","versionId":"default/score@v1","cancelInFlight":true}`
	if err := requestSchema(t, operation).VisitJSON(jsonValue(t, body)); err != nil {
		t.Fatal(err)
	}
	response := adminCall(t, server.Handler(), http.MethodPost, path, body, http.StatusAccepted)
	checkAdminResponse(t, operation, response)
}

func TestAdminOpenAPICallerKeyOmissionAndClear(t *testing.T) {
	t.Parallel()
	api := loadAdminOpenAPI(t)
	handler := newAdminContractServer(t).Handler()
	operation := api.Paths.Find("/admin/v1/namespaces/{ns}/caller-keys/{name}").Put
	schema := requestSchema(t, operation)
	var revision string
	put := func(body string) adminv1.CallerKeyWriteResponse {
		t.Helper()
		if err := schema.VisitJSON(jsonValue(t, body)); err != nil {
			t.Fatalf("caller key write %s: %v", body, err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPut,
			"/admin/v1/namespaces/default/caller-keys/demo", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-token")
		req.Header.Set("If-Match", revision)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("caller key write status=%d; body=%s", res.Code, res.Body)
		}
		checkAdminResponse(t, operation, res)
		var output adminv1.CallerKeyWriteResponse
		if err := json.Unmarshal(res.Body.Bytes(), &output); err != nil {
			t.Fatal(err)
		}
		revision = output.Meta.Revision
		return output
	}
	before := put(`{"subject":"service","description":"owner","allowedEntries":["chat"],"allowedModels":["model"]}`)
	after := put(`{"rotate":true}`)
	if after.Secret == "" || after.Secret == before.Secret || after.Spec.Subject != before.Spec.Subject ||
		after.Spec.Description != before.Spec.Description || len(after.Spec.AllowedEntries) != 1 ||
		after.Spec.AllowedModels == nil || len(*after.Spec.AllowedModels) != 1 {
		t.Fatalf("rotation did not preserve the documented scopes and metadata: %+v", after.Spec)
	}
	cleared := put(`{"subject":"","description":"","allowedModels":null,"allowedEntries":[]}`)
	if cleared.Secret != "" || cleared.Spec.Subject != "demo" || cleared.Spec.Description != "" ||
		cleared.Spec.AllowedModels != nil || len(cleared.Spec.AllowedEntries) != 0 {
		t.Fatalf("explicit clear did not remove the documented scopes and metadata: %+v", cleared.Spec)
	}
}

func TestAdminOpenAPIReleaseAndReservedGRPCStatus(t *testing.T) {
	t.Parallel()
	api := loadAdminOpenAPI(t)
	server := newAdminContractServer(t)
	server.ReleaseSubmitter = &contractReleaseSubmitter{}
	handler := server.Handler()
	const pathReleases = "/admin/v1/releases"
	create := api.Paths.Find(pathReleases).Post
	input := requestSchema(t, create)
	const inputJSON = `{"requestId":"publish-1","selections":[]}`
	preview := adminCall(t, handler, http.MethodPost, pathReleases+"/preview", inputJSON, 200)
	ref := jsonValue(t, preview.Body.String()).(map[string]any)["previewRef"].(string)
	valid := `{"requestId":"publish-1","selections":[],"previewRef":"` + ref + `"}`
	const invalid = `{"selections":[]}`
	if err := input.VisitJSON(jsonValue(t, valid)); err != nil {
		t.Fatalf("valid release request: %v", err)
	}
	if err := input.VisitJSON(jsonValue(t, invalid)); err == nil {
		t.Fatal("release request schema permits missing requestId")
	}
	checkAdminResponse(t, create, adminCall(t, handler, http.MethodPost, pathReleases, invalid, http.StatusBadRequest))

	for _, response := range []struct {
		method string
		path   string
		body   string
		op     *openapi3.Operation
		status int
	}{
		{http.MethodPost, pathReleases, valid, create, http.StatusAccepted},
		{http.MethodGet, pathReleases + "/publish-1", "", api.Paths.Find(pathReleases + "/{id}").Get, http.StatusOK},
	} {
		checkAdminResponse(t, response.op, adminCall(t, handler, response.method, response.path, response.body, response.status))
		schema := adminResponseSchema(t, response.op, response.status)
		if err := schema.VisitJSON(jsonValue(t, `{"id":"publish-1"}`)); err == nil {
			t.Errorf("release response %d permits a missing release identity", response.status)
		}
	}
	server.Tokens["group-reader"] = admin.TokenGrant{
		Subject:       "group-reader",
		Permissions:   map[string]bool{adminv1.PermissionReleaseRead: true},
		ReleaseGroups: map[string]bool{"another-group": true},
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, pathReleases+"/publish-1", nil)
	req.Header.Set("Authorization", "Bearer group-reader")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("release read outside granted group: status=%d, want 403", res.Code)
	}
	path := api.Paths.Find("/admin/v1/grpc-status")
	if path == nil || path.Get == nil || path.Get.Responses.Status(http.StatusOK) != nil {
		t.Fatal("reserved Admin gRPC status must not advertise success")
	}
	if err := adminResponseSchema(t, path.Get, http.StatusNotImplemented).VisitJSON(
		jsonValue(t, `{"status":"stub","note":"not wired"}`),
	); err != nil {
		t.Fatalf("reserved status payload: %v", err)
	}
}

// contractReleaseSubmitter stands in only for release coordination. The live
// Admin handlers still decode, compile, check preconditions and encode JSON.
type contractReleaseSubmitter struct {
	result adminv1.Release
}

func (s *contractReleaseSubmitter) Submit(_ context.Context, req adminv1.ReleaseRequest, plan planv1.Plan) (adminv1.Release, error) {
	s.result = adminv1.Release{
		ID: req.RequestID, RequestID: req.RequestID, ReleaseGroup: req.ReleaseGroup, BaseRevision: req.BaseRevision,
		CandidateRevision: plan.Revision, PlanDigest: plan.Digest, State: "preparing",
		Members: []adminv1.ReleaseMemberStatus{{InstanceID: "dp-1", SessionGeneration: "1"}},
	}
	return s.result, nil
}

func (s *contractReleaseSubmitter) GetRelease(_ context.Context, _ string) (adminv1.Release, error) {
	return s.result, nil
}

func TestPlanJSONSchemaAndCanonicalDigest(t *testing.T) {
	t.Parallel()
	schema := loadJSONSchema(t, "../../api/plan/v1/plan.schema.json")
	const fixture = "testdata/static-chat/plan.json"
	wire := jsonValue(t, readText(t, fixture)).(map[string]any)
	if err := schema.Validate(wire); err != nil {
		t.Fatalf("plan wire fixture: %v", err)
	}
	var plan planv1.Plan
	readJSON(t, fixture, &plan)
	canonical, err := plan.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	canonicalValue := jsonValue(t, string(canonical)).(map[string]any)
	if err := schema.Validate(canonicalValue); err != nil {
		t.Fatalf("canonical plan: %v", err)
	}
	digest, err := plan.ComputeDigest()
	if err != nil || canonicalValue["digest"] != "" || digest != wire["digest"] {
		t.Fatalf("digest=%s, wire=%s, canonical digest=%v, error=%v", digest, wire["digest"], canonicalValue["digest"], err)
	}
	wire["stages"].([]any)[0].(map[string]any)["scoreWeight"] = "1"
	if err := schema.Validate(wire); err == nil {
		t.Fatal("plan schema accepts a string scoreWeight")
	}
}

func TestSyncHTTPEnvelopeSchema(t *testing.T) {
	t.Parallel()
	const path = "../../api/sync/v1/http-exchange.schema.json"
	request := loadJSONSchema(t, path+"#/$defs/request")
	response := loadJSONSchema(t, path+"#/$defs/response")
	for _, tt := range []struct {
		schema *jsonschema.Schema
		body   string
		valid  bool
	}{
		{request, `{"messages":[{"hello":{"instanceId":"dp-1","appliedRevision":""}}]}`, true},
		{request, `{"connectionId":"conn-1","callerKeyVersion":10000000000000000001}`, true},
		{request, `{"connectionId":"conn-1","callerKeyGeneration":0}`, true},
		{request, `{"connectionId":"conn-1","callerKeyVersion":"2"}`, false},
		{request, `{"connectionId":"conn-1","callerKeyGeneration":-1}`, false},
		{request, `{"messages":[{"hello":{},"applied":{}}]}`, false},
		{response, `{"connectionId":"conn-1","messages":[{"helloAck":{"releaseGroup":"test","selectedSyncVersion":"sync/v1","sessionGeneration":"session-1"}}]}`, true},
		{response, `{"connectionId":"conn-1","messages":[{"helloAck":{}}]}`, false},
		{response, `{"connectionId":"conn-1","messages":[{"callerKeys":{}}]}`, false},
		{response, `{"connectionId":"conn-1","callerKeys":{"version":8,"keys":null}}`, true},
		{response, `{"connectionId":"conn-1","callerKeys":{"version":8,"generation":2,"keys":[]}}`, true},
		{response, `{"connectionId":"conn-1","callerKeys":{"version":8,"keys":[{"secret":"not-on-the-wire"}]}}`, false},
		{response, `{"connectionId":"conn-1","callerKeyAuthority":{"protocol":"ordered/v1","status":"required"}}`, true},
		{response, `{"connectionId":"conn-1","callerKeyAuthority":{"protocol":"ordered/v1","status":"unavailable"}}`, true},
		{response, `{"connectionId":"conn-1","callerKeyAuthority":{"protocol":"ordered/v1","status":"conflict","generation":2,"version":8}}`, true},
		{response, `{"connectionId":"conn-1","callerKeyAuthority":{"protocol":"ordered/v1","status":"unchanged","generation":2,"version":8}}`, true},
		{response, `{"connectionId":"conn-1","callerKeyAuthority":{"protocol":"ordered/v1","status":"unchanged","version":8}}`, false},
		{response, `{"connectionId":"conn-1","callerKeyAuthority":{"protocol":"ordered/v1","status":"snapshot","generation":2,"version":8}}`, false},
		{response, `{"connectionId":"conn-1","callerKeyAuthority":{"protocol":"ordered/v1","status":"unchanged","generation":2,"version":8},"callerKeys":{"version":8,"generation":2,"keys":[]}}`, false},
	} {
		err := tt.schema.Validate(jsonValue(t, tt.body))
		if (err == nil) != tt.valid {
			t.Errorf("validation of %s: %v (valid=%t)", tt.body, err, tt.valid)
		}
	}
	keys := syncv1.CallerKeySnapshot{Version: 9, Generation: 2, Keys: []syncv1.CallerKeyEntry{{
		Namespace: "default", Name: "demo", Revision: "2", Algorithm: "example",
		Salt: "fixture-salt", Hash: "fixture-hash", Subject: "caller", Enabled: true,
		AllowedModels: &[]string{},
	}}}
	raw, err := json.Marshal(map[string]any{
		"connectionId": "conn-1", "callerKeys": keys,
		"callerKeyAuthority": syncv1.CallerKeyAuthority{
			Protocol: syncv1.CallerKeyAuthorityProtocol, Status: syncv1.CallerKeySyncSnapshot,
			Generation: keys.Generation, Version: keys.Version,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Validate(jsonValue(t, string(raw))); err != nil {
		t.Fatalf("marshaled CallerKey snapshot: %v", err)
	}
}

func newAdminContractServer(t *testing.T) *admin.Server {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "contract.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	return admin.New(st, registry.New())
}

func loadAdminOpenAPI(t *testing.T) *openapi3.T {
	t.Helper()
	api, err := openapi3.NewLoader().LoadFromFile("../../api/admin/v1/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := api.Validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return api
}

func requestSchema(t *testing.T, op *openapi3.Operation) *openapi3.Schema {
	t.Helper()
	if op.RequestBody == nil || !op.RequestBody.Value.Required {
		t.Fatal("operation has no required request body")
	}
	media := op.RequestBody.Value.Content.Get("application/json")
	if media == nil || media.Schema == nil {
		t.Fatal("operation has no JSON request schema")
	}
	return media.Schema.Value
}

func adminResponseSchema(t *testing.T, op *openapi3.Operation, status int) *openapi3.Schema {
	t.Helper()
	res := op.Responses.Value(strconv.Itoa(status))
	if res == nil {
		t.Fatalf("no response documented for %d", status)
	}
	media := res.Value.Content.Get("application/json")
	if media == nil || media.Schema == nil {
		t.Fatalf("no JSON response schema for %d", status)
	}
	return media.Schema.Value
}

func adminCall(t *testing.T, handler http.Handler, method, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != status {
		t.Fatalf("%s %s: HTTP %d, want %d; body=%s", method, path, res.Code, status, res.Body)
	}
	return res
}

func checkAdminResponse(t *testing.T, op *openapi3.Operation, res *httptest.ResponseRecorder) {
	t.Helper()
	if err := adminResponseSchema(t, op, res.Code).VisitJSON(jsonValue(t, res.Body.String())); err != nil {
		t.Fatalf("HTTP %d response does not match schema: %v", res.Code, err)
	}
}

func loadJSONSchema(t *testing.T, path string) *jsonschema.Schema {
	t.Helper()
	schema, err := jsonschema.NewCompiler().Compile(path)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func jsonValue(t *testing.T, raw string) any {
	t.Helper()
	value, err := jsonschema.UnmarshalJSON(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestAdminCapabilityView(t *testing.T) {
	doc := loadAdminOpenAPI(t)
	const path = "/admin/v1/capabilities"
	res := adminCall(t, newAdminContractServer(t).Handler(), http.MethodGet, path, "", http.StatusOK)
	checkAdminResponse(t, doc.Paths.Find(path).Get, res)
}
