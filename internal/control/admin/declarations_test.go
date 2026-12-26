package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestEntryCRUDRequiresBearerAndPreservesCAS(t *testing.T) {
	st := openStore(t)
	server := admin.New(st, registry.New())

	spec := adminv1.EntrySpec{
		ReleaseGroup: "local",
		Listener:     "data",
		Host:         "chat.example.test",
		PathPrefix:   "/",
		MatchMode:    "by_model",
		Protocol:     adminv1.PluginMount{Active: "openai-chat@builtin"},
	}
	unauthorized := requestJSON(t, server.Handler(), http.MethodPut,
		"/admin/v1/namespaces/default/entries/chat", "", "", spec)
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d, want 401", unauthorized.Code)
	}

	createdResponse := requestJSON(t, server.Handler(), http.MethodPut,
		"/admin/v1/namespaces/default/entries/chat", "test-token", "", spec)
	if createdResponse.Code != http.StatusOK {
		t.Fatalf("create status = %d, body=%s", createdResponse.Code, createdResponse.Body.String())
	}
	var created adminv1.Entry
	decodeResponse(t, createdResponse, &created)
	if created.Meta.Revision == "" {
		t.Fatal("created revision is empty")
	}
	if created.Meta.Source.Kind != "admin" || created.Meta.Source.ExternalID != "test-user" {
		t.Fatalf("server source = %#v", created.Meta.Source)
	}

	changed := spec
	changed.Host = "new.example.test"
	mismatch := requestJSON(t, server.Handler(), http.MethodPut,
		"/admin/v1/namespaces/default/entries/chat", "test-token", "wrong-revision", changed)
	if mismatch.Code != http.StatusPreconditionFailed {
		t.Fatalf("mismatch status = %d, body=%s", mismatch.Code, mismatch.Body.String())
	}

	gotResponse := requestJSON(t, server.Handler(), http.MethodGet,
		"/admin/v1/namespaces/default/entries/chat", "test-token", "", nil)
	var got adminv1.Entry
	decodeResponse(t, gotResponse, &got)
	if got.Spec.Host != spec.Host || got.Meta.Revision != created.Meta.Revision {
		t.Fatalf("CAS mismatch overwrote entry: %#v", got)
	}

	updatedResponse := requestJSON(t, server.Handler(), http.MethodPut,
		"/admin/v1/namespaces/default/entries/chat", "test-token", created.Meta.Revision, changed)
	if updatedResponse.Code != http.StatusOK {
		t.Fatalf("update status = %d, body=%s", updatedResponse.Code, updatedResponse.Body.String())
	}
	var updated adminv1.Entry
	decodeResponse(t, updatedResponse, &updated)
	if updated.Meta.Revision == created.Meta.Revision || updated.Spec.Host != changed.Host {
		t.Fatalf("entry was not updated: %#v", updated)
	}

	_, err := st.Snapshot(context.Background(), store.Key{
		Namespace: "_system", Kind: "release_group", Name: "local",
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("draft write changed desired pointer: %v", err)
	}
}

func TestDeclarationSourceComesFromSyncHeaders(t *testing.T) {
	st := openStore(t)
	server := admin.New(st, registry.New())
	spec := map[string]any{
		"releaseGroup": "local",
		"listener":     "data",
		"host":         "chat.example.test",
		"pathPrefix":   "/",
		"matchMode":    "by_model",
		"protocol":     map[string]string{"active": "openai-chat@builtin"},
		"source":       map[string]string{"kind": "crd", "externalId": "spoofed"},
	}
	spoofed := requestJSON(t, server.Handler(), http.MethodPut,
		"/admin/v1/namespaces/default/entries/chat", "test-token", "", spec)
	if spoofed.Code != http.StatusOK {
		t.Fatalf("create status = %d, body=%s", spoofed.Code, spoofed.Body.String())
	}
	var created adminv1.Entry
	decodeResponse(t, spoofed, &created)
	if created.Meta.Source.Kind != adminv1.SourceKindAdmin || created.Meta.Source.ExternalID != "test-user" {
		t.Fatalf("body source was stored: %#v", created.Meta.Source)
	}
	if created.Meta.UID != "Entry/default/chat" {
		t.Fatalf("admin uid = %q", created.Meta.UID)
	}

	headers := map[string]string{
		adminv1.HeaderSourceKind:       adminv1.SourceKindCRD,
		adminv1.HeaderSourceExternalID: "fixture-uid",
		adminv1.HeaderSourceGeneration: "7",
	}
	credentials := &fakeCredentials{}
	server.Credentials = credentials
	cases := []struct {
		path string
		body any
	}{
		{"/entries/other", spec},
		{"/entries/chat/routes/model", adminv1.ModelRouteSpec{}},
		{"/pools/pool", adminv1.BackendPoolSpec{}},
		{"/plugins/plugin/versions/v1", adminv1.PluginVersionSpec{}},
		{"/credentials/upstream", adminv1.CredentialWrite{}},
	}
	for _, tt := range cases {
		t.Run(tt.path, func(t *testing.T) {
			path := "/admin/v1/namespaces/default" + tt.path
			response := requestJSONHeaders(t, server.Handler(), http.MethodPut, path, "test-token", "", tt.body, headers)
			var apiErr adminv1.APIError
			decodeResponse(t, response, &apiErr)
			if response.Code != http.StatusForbidden || apiErr.Code != adminv1.ErrorForbidden {
				t.Fatalf("CRD source status = %d, body=%s; want 403 forbidden", response.Code, response.Body.String())
			}
			if tt.path != "/credentials/upstream" {
				got := requestJSON(t, server.Handler(), http.MethodGet, path, "test-token", "", nil)
				if got.Code != http.StatusNotFound {
					t.Fatalf("write changed draft: GET status = %d, body=%s", got.Code, got.Body.String())
				}
			}
		})
	}
	if credentials.putCalls != 0 {
		t.Fatalf("unauthorized source reached credential service %d times", credentials.putCalls)
	}
}

func TestOperatorGrantCanMirrorAllCRDKinds(t *testing.T) {
	server := admin.New(openStore(t), registry.New())
	credentials := &fakeCredentials{}
	server.Credentials = credentials
	const token = "fixture-native-sync-token"
	if err := server.BindOperator(t.Context(), token, "default", "default", admin.OperatorTokenGrant()); err != nil {
		t.Fatal(err)
	}

	const ns = "/admin/v1/namespaces/default"
	paths := []string{
		ns + "/entries/chat", ns + "/entries/chat/routes/model", ns + "/pools/pool",
		ns + "/plugins/observer/versions/v1", ns + "/credentials/upstream",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			// Both object UID and generation are mandatory.
			headers := map[string]string{adminv1.HeaderSourceKind: adminv1.SourceKindCRD}
			put := func(want int) *httptest.ResponseRecorder {
				t.Helper()
				res := requestJSONHeaders(t, server.Handler(), http.MethodPut, path, token, "", map[string]string{}, headers)
				if res.Code != want {
					t.Fatalf("PUT %s = %d, want %d: %s", path, res.Code, want, res.Body.String())
				}
				return res
			}
			put(http.StatusBadRequest)
			headers[adminv1.HeaderSourceExternalID] = "fixture-uid"
			put(http.StatusBadRequest)
			headers[adminv1.HeaderSourceGeneration] = "1"
			var result struct {
				Meta adminv1.ResourceMeta `json:"meta"`
			}
			decodeResponse(t, put(http.StatusOK), &result)
			if result.Meta.Source != (adminv1.Source{Kind: adminv1.SourceKindCRD, ExternalID: "fixture-uid", Generation: "1"}) {
				t.Fatalf("source = %#v", result.Meta.Source)
			}
			got := requestJSON(t, server.Handler(), http.MethodGet, path, token, "", nil)
			if got.Code != http.StatusOK {
				t.Fatalf("GET %s = %d: %s", path, got.Code, got.Body.String())
			}
			deleted := requestJSON(t, server.Handler(), http.MethodDelete, path, token, result.Meta.Revision, nil)
			if deleted.Code != http.StatusForbidden {
				t.Fatalf("DELETE %s = %d: %s", path, deleted.Code, deleted.Body.String())
			}
		})
	}
	if credentials.putCalls != 1 || credentials.source.Kind != adminv1.SourceKindCRD {
		t.Fatalf("credential service got %d writes with source %#v", credentials.putCalls, credentials.source)
	}
}

func TestPermissionSetIsEnforced(t *testing.T) {
	st := openStore(t)
	server := admin.New(st, registry.New())
	server.Tokens = map[string]admin.TokenGrant{
		"read-only": {
			Subject:     "reader",
			Permissions: map[string]bool{adminv1.PermissionEntryRead: true},
		},
	}
	response := requestJSON(t, server.Handler(), http.MethodPut,
		"/admin/v1/namespaces/default/entries/chat", "read-only", "", adminv1.EntrySpec{})
	if response.Code != http.StatusForbidden {
		t.Fatalf("forbidden status = %d, want 403", response.Code)
	}
}

func TestPoolRoutePluginAndCredentialRoutes(t *testing.T) {
	st := openStore(t)
	server := admin.New(st, registry.New())
	credentials := &fakeCredentials{}
	server.Credentials = credentials

	cases := []struct {
		name   string
		target string
		body   any
	}{
		{
			name:   "route",
			target: "/admin/v1/namespaces/default/entries/chat/routes/mock-gpt",
			body: adminv1.ModelRouteSpec{
				Model: "mock-gpt", OperationID: "openai.chat",
				Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}},
			},
		},
		{
			name:   "pool",
			target: "/admin/v1/namespaces/default/pools/pool-a",
			body: adminv1.BackendPoolSpec{
				Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
				UpstreamAuth: "none",
			},
		},
		{
			name:   "plugin",
			target: "/admin/v1/namespaces/default/plugins/audit/versions/v1",
			body: adminv1.PluginVersionSpec{
				Version: "v1", Category: "observer", Carrier: "grpc",
				ImplementationID: "grpc/audit/v1", Stages: []string{"ConsumeEvents"},
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			response := requestJSON(t, server.Handler(), http.MethodPut,
				testCase.target, "test-token", "", testCase.body)
			if response.Code != http.StatusOK {
				t.Fatalf("put status = %d, body=%s", response.Code, response.Body.String())
			}
			response = requestJSON(t, server.Handler(), http.MethodGet,
				testCase.target, "test-token", "", nil)
			if response.Code != http.StatusOK {
				t.Fatalf("get status = %d, body=%s", response.Code, response.Body.String())
			}
		})
	}

	response := requestJSON(t, server.Handler(), http.MethodPut,
		"/admin/v1/namespaces/default/credentials/upstream-key", "test-token", "",
		adminv1.CredentialWrite{Material: []byte("not-returned"), Metadata: map[string]string{"owner": "test"}})
	if response.Code != http.StatusOK {
		t.Fatalf("credential put status = %d, body=%s", response.Code, response.Body.String())
	}
	if bytes.Contains(response.Body.Bytes(), []byte("not-returned")) {
		t.Fatal("credential material was returned by Admin API")
	}
	if credentials.putCalls != 1 {
		t.Fatalf("credential service put calls = %d", credentials.putCalls)
	}
	if credentials.source.Kind != "admin" || credentials.source.ExternalID != "test-user" {
		t.Fatalf("credential source = %#v", credentials.source)
	}
}

func TestPreviewDoesNotSubmitAndPublishDoes(t *testing.T) {
	st := openStore(t)
	server := admin.New(st, registry.New())
	compiled := planv1.Plan{
		SchemaVersion: planv1.SchemaVersion,
		ReleaseGroup:  "local",
		Revision:      "candidate-1",
		Digest:        "sha256:test",
	}
	compilerFake := &fakeCompiler{plan: compiled}
	submitter := &fakeSubmitter{}
	server.Compiler = compilerFake
	server.ReleaseSubmitter = submitter

	previewRequest := adminv1.PreviewRequest{ReleaseGroup: "local", RequestID: "request-1"}
	response := requestJSON(t, server.Handler(), http.MethodPost,
		"/admin/v1/releases/preview", "test-token", "", previewRequest)
	if response.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body=%s", response.Code, response.Body.String())
	}
	if submitter.calls != 0 {
		t.Fatalf("preview submitted %d releases", submitter.calls)
	}
	if _, err := st.Snapshot(context.Background(), store.Key{
		Namespace: "_system", Kind: "release_group", Name: "local",
	}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("preview changed desired pointer: %v", err)
	}

	var preview adminv1.PreviewResponse
	decodeResponse(t, response, &preview)
	releaseRequest := adminv1.ReleaseRequest{PreviewRef: preview.PreviewRef, RequestID: "request-1", ReleaseGroup: "local"}
	response = requestJSON(t, server.Handler(), http.MethodPost,
		"/admin/v1/releases", "test-token", "", releaseRequest)
	if response.Code != http.StatusAccepted {
		t.Fatalf("publish status = %d, body=%s", response.Code, response.Body.String())
	}
	if submitter.calls != 1 || submitter.plan.Digest != compiled.Digest {
		t.Fatalf("publish calls=%d plan=%#v", submitter.calls, submitter.plan)
	}
}

func TestPreviewCompilesSelectedStoredDeclarations(t *testing.T) {
	st := openStore(t)
	server := admin.New(st, registry.New())
	credentials := &fakeCredentials{}
	server.Credentials = credentials

	entryRevision := putRevision(t, server.Handler(),
		"/admin/v1/namespaces/default/entries/chat",
		adminv1.EntrySpec{
			ReleaseGroup: "local", Listener: "data", Host: "chat.example.test",
			PathPrefix: "/", MatchMode: "by_model",
			Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		},
	)
	routeRevision := putRevision(t, server.Handler(),
		"/admin/v1/namespaces/default/entries/chat/routes/mock-gpt",
		adminv1.ModelRouteSpec{
			Model: "mock-gpt", OperationID: "openai.chat",
			Targets: []adminv1.RouteTarget{{Pool: "pool-a", Weight: 100}},
		},
	)
	poolRevision := putRevision(t, server.Handler(),
		"/admin/v1/namespaces/default/pools/pool-a",
		adminv1.BackendPoolSpec{
			Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
			UpstreamModel: "mock-a", CredentialRef: "mock-key",
			Capabilities: map[string]string{"operation": "openai.chat", "streaming": "true"},
			StaticEndpoints: []adminv1.Endpoint{{
				ID: "endpoint-a", Generation: "generation-a",
				Address: "http://192.0.2.10:8000", Selectable: true,
			}},
		},
	)
	credentialResponse := requestJSON(t, server.Handler(), http.MethodPut,
		"/admin/v1/namespaces/default/credentials/mock-key", "test-token", "",
		adminv1.CredentialWrite{Material: []byte("credential")})
	var credential adminv1.Credential
	decodeResponse(t, credentialResponse, &credential)
	// The fake service does not persist the credential head.
	if err := st.Txn(t.Context(), func(tx store.Txn) error {
		return tx.Put(t.Context(), store.Object{Key: store.Key{Namespace: "default", Kind: "credential", Name: "mock-key"}, Revision: credential.Meta.Revision, Payload: credentialResponse.Body.Bytes()}, "")
	}); err != nil {
		t.Fatal(err)
	}

	response := requestJSON(t, server.Handler(), http.MethodPost,
		"/admin/v1/releases/preview", "test-token", "", adminv1.PreviewRequest{
			ReleaseGroup: "local",
			Selections: []adminv1.ResourceSelection{
				{Namespace: "default", Kind: "Entry", Name: "chat", Revision: entryRevision},
				{Namespace: "default", Kind: "ModelRoute", Name: "mock-gpt", Revision: routeRevision},
				{Namespace: "default", Kind: "BackendPool", Name: "pool-a", Revision: poolRevision},
				{Namespace: "default", Kind: "Credential", Name: "mock-key", Revision: credential.Meta.Revision},
			},
		})
	if response.Code != http.StatusOK {
		t.Fatalf("preview status = %d, body=%s", response.Code, response.Body.String())
	}
	var result struct {
		Plan planv1.Plan       `json:"plan"`
		Diff admin.PreviewDiff `json:"diff"`
	}
	decodeResponse(t, response, &result)
	if result.Plan.Digest == "" || len(result.Plan.SelectedDeclarations) != 4 {
		t.Fatalf("compiled plan = %#v", result.Plan)
	}
	if result.Diff.CandidateRevision != result.Plan.Revision {
		t.Fatalf("preview diff = %#v, plan revision=%q", result.Diff, result.Plan.Revision)
	}
}

type fakeCompiler struct {
	plan   planv1.Plan
	issues []adminv1.Issue
	input  compiler.Input
}

func (f *fakeCompiler) Compile(_ context.Context, input compiler.Input) (planv1.Plan, []adminv1.Issue) {
	f.input = input
	return f.plan, f.issues
}

type fakeSubmitter struct {
	calls int
	plan  planv1.Plan
}

func (f *fakeSubmitter) Submit(
	_ context.Context,
	request adminv1.ReleaseRequest,
	plan planv1.Plan,
) (adminv1.Release, error) {
	f.calls++
	f.plan = plan
	return adminv1.Release{
		ID:                "release-1",
		RequestID:         request.RequestID,
		ReleaseGroup:      request.ReleaseGroup,
		CandidateRevision: plan.Revision,
		PlanDigest:        plan.Digest,
		State:             "Accepted",
	}, nil
}

type fakeCredentials struct {
	putCalls int
	value    adminv1.Credential
	source   adminv1.Source
}

func (f *fakeCredentials) PutCredential(
	ctx context.Context,
	namespace, name, _ string,
	_ adminv1.CredentialWrite,
) (adminv1.Credential, error) {
	f.putCalls++
	f.source, _ = admin.SourceFromContext(ctx)
	f.value = adminv1.Credential{
		Meta: adminv1.ResourceMeta{Namespace: namespace, Name: name, Revision: "credential-revision-1"},
		Versions: []adminv1.CredentialVersion{{
			Version: "credential-version-1", Status: "active",
			Masked: map[string]string{"suffix": "****"},
		}},
	}
	return f.value, nil
}

func (f *fakeCredentials) GetCredential(context.Context, string, string) (adminv1.Credential, error) {
	return f.value, nil
}

func (f *fakeCredentials) DeleteCredential(context.Context, string, string, string) error {
	return nil
}

func openStore(t *testing.T) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "admin.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return st
}

func requestJSON(
	t *testing.T,
	handler http.Handler,
	method, target, token, ifMatch string,
	body any,
) *httptest.ResponseRecorder {
	t.Helper()
	return requestJSONHeaders(t, handler, method, target, token, ifMatch, body, nil)
}

func requestJSONHeaders(
	t *testing.T,
	handler http.Handler,
	method, target, token, ifMatch string,
	body any,
	headers map[string]string,
) *httptest.ResponseRecorder {
	t.Helper()
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	request := httptest.NewRequestWithContext(context.Background(), method, target, bytes.NewReader(raw))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if ifMatch != "" {
		request.Header.Set("If-Match", ifMatch)
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func decodeResponse(t *testing.T, response *httptest.ResponseRecorder, output any) {
	t.Helper()
	if err := json.Unmarshal(response.Body.Bytes(), output); err != nil {
		t.Fatalf("decode response %q: %v", response.Body.String(), err)
	}
}

func putRevision(t *testing.T, handler http.Handler, target string, body any) string {
	t.Helper()
	response := requestJSON(t, handler, http.MethodPut, target, "test-token", "", body)
	if response.Code != http.StatusOK {
		t.Fatalf("put %s status = %d, body=%s", target, response.Code, response.Body.String())
	}
	var result struct {
		Meta adminv1.ResourceMeta `json:"meta"`
	}
	decodeResponse(t, response, &result)
	if result.Meta.Revision == "" {
		t.Fatalf("put %s returned empty revision", target)
	}
	return result.Meta.Revision
}
