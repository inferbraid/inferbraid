package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestRejectDuplicateMountDeclarations(t *testing.T) {
	server := admin.New(openStore(t), registry.New())
	operator := admin.New(openStore(t), registry.New())
	if err := operator.BindOperator(t.Context(), "operator", "default", "default", admin.OperatorTokenGrant()); err != nil {
		t.Fatal(err)
	}
	crdHeaders := map[string]string{
		adminv1.HeaderSourceGeneration: "1",
		adminv1.HeaderSourceKind:       adminv1.SourceKindCRD,
		adminv1.HeaderSourceExternalID: "fixture-uid",
	}
	const ns = "/admin/v1/namespaces/default"
	for _, tc := range []struct{ path, body string }{
		{"/entries/chat", `{"protocol":{"config":{},"Config":{"x":1}}}`},
		{"/entries/chat", `{"releaseGroup":"default","ReleaseGroup":"default"}`},
		{"/entries/chat/routes/model", `{"l1Pipeline":{"match":[],"Match":[]}}`},
		{"/pools/pool", `{"l2Pipeline":{"score":[{"config":{},"\u0043onfig":{}}]}}`},
		{"/entries/chat", `{"primaryAuth":{"active":"api-key@builtin","config":{"keys":{"private-key":"a","private-key":"b"}}}}`},
		{"/entries/chat/routes/model", `{"requestAdmitPipeline":[{"config":{"nested":[{"private-key":1,"private-\u006bey":2}]}}]}`},
		{"/pools/pool", `{"l2Pipeline":{"score":[{"config":{},"\u0063onfig":{}}]}}`},
	} {
		for _, token := range []string{"test-token", "operator"} {
			handler := server.Handler()
			var headers map[string]string
			if token == "operator" {
				handler = operator.Handler()
				headers = crdHeaders
			}
			resp := requestJSONHeaders(t, handler, http.MethodPut, ns+tc.path, token, "", json.RawMessage(tc.body), headers)
			if resp.Code != http.StatusBadRequest || !bytes.Contains(resp.Body.Bytes(), []byte("duplicate JSON")) || bytes.Contains(resp.Body.Bytes(), []byte("private-key")) {
				t.Fatalf("%s PUT %s: %d %s", token, tc.path, resp.Code, resp.Body)
			}
			got := requestJSON(t, handler, http.MethodGet, ns+tc.path, token, "", nil)
			if got.Code != http.StatusNotFound {
				t.Fatalf("draft persisted: %d", got.Code)
			}
		}
	}
	good := json.RawMessage(`{"l2Pipeline":{"score":[{"active":"weighted@builtin","config":{"weights":{"x":9007199254740993,"X":1}}}]}}`)
	accepted := requestJSONHeaders(t, operator.Handler(), http.MethodPut, ns+"/pools/pool", "operator", "", good, crdHeaders)
	if accepted.Code != http.StatusOK {
		t.Fatalf("authorized Operator PUT: %d %s", accepted.Code, accepted.Body)
	}
	putRevision(t, server.Handler(), ns+"/pools/pool", good)
	got := requestJSON(t, server.Handler(), http.MethodGet, ns+"/pools/pool", "test-token", "", nil)
	if got.Code != http.StatusOK || !bytes.Contains(got.Body.Bytes(), []byte("9007199254740993")) || !bytes.Contains(got.Body.Bytes(), []byte(`"X":1`)) {
		t.Fatalf("config changed: %s", got.Body)
	}
}

type ambiguousVersion struct{}

func (ambiguousVersion) ReadDeclarationVersion(_ context.Context, key store.Key, revision string) (store.Object, error) {
	return store.Object{Key: key, Revision: revision, Payload: []byte(`{"spec":{"protocol":{"config":{"x":1,"x":2}}}}`)}, nil
}

func assertRejectedSelection(t *testing.T, path string, resp *httptest.ResponseRecorder) {
	t.Helper()
	// Preview validates historical configuration. Publication first checks
	// the committed rollback target, which these fixtures do not have.
	wantStatus, wantCode := http.StatusBadRequest, adminv1.ErrorInvalidArgument
	if path == "/admin/v1/releases" {
		wantStatus, wantCode = http.StatusForbidden, adminv1.ErrorForbidden
	}
	var failure adminv1.APIError
	if resp.Code != wantStatus || json.Unmarshal(resp.Body.Bytes(), &failure) != nil ||
		failure.Status != wantStatus || failure.Code != wantCode ||
		failure.Message != "release request rejected" || len(failure.Issues) != 0 || bytes.Contains(resp.Body.Bytes(), []byte("duplicate JSON")) {
		t.Fatalf("expected a redacted invalid selection, got %d %s", resp.Code, resp.Body)
	}
}

func TestRejectAmbiguousHistoricalSelection(t *testing.T) {
	server := admin.New(openStore(t), registry.New())
	server.DeclarationVersions = ambiguousVersion{}
	submitter := &fakeSubmitter{}
	server.ReleaseSubmitter = submitter
	t.Cleanup(func() {
		if submitter.calls != 0 {
			t.Errorf("rejected selection submitted %d times", submitter.calls)
		}
	})
	for _, path := range []string{"/admin/v1/releases/preview", "/admin/v1/releases"} {
		resp := requestJSON(t, server.Handler(), http.MethodPost, path, "test-token", "", adminv1.ReleaseRequest{
			RequestID: "legacy", ReleaseGroup: "local", Selections: []adminv1.ResourceSelection{{Kind: "BackendPool", Name: "pool", Revision: "old"}},
		})
		assertRejectedSelection(t, path, resp)
	}
}

type scopedVersions struct{}

func (scopedVersions) ReadDeclarationVersion(_ context.Context, key store.Key, revision string) (store.Object, error) {
	payload := `{"spec":{"releaseGroup":"foreign","protocol":{"config":{"x":1,"x":2}}}}`
	if key.Name == "clean" {
		payload = `{"spec":{"releaseGroup":"foreign"}}`
	}
	if key.Name == "local" {
		payload = `{"spec":{"releaseGroup":"local","protocol":{"config":{},"Config":{}}}}`
	}
	return store.Object{Key: key, Revision: revision, Payload: []byte(payload)}, nil
}

func TestHistoricalEntryScopeBeforeConfig(t *testing.T) {
	server := admin.New(openStore(t), registry.New())
	server.DeclarationVersions = scopedVersions{}
	submitter := &fakeSubmitter{}
	server.ReleaseSubmitter = submitter
	t.Cleanup(func() {
		if submitter.calls != 0 {
			t.Errorf("rejected selection submitted %d times", submitter.calls)
		}
	})
	grant := server.Tokens["test-token"]
	grant.ReleaseGroups = map[string]bool{"local": true}
	server.Tokens["scoped"] = grant
	for _, path := range []string{"/admin/v1/releases/preview", "/admin/v1/releases"} {
		var denial string
		for _, name := range []string{"clean", "ambiguous", "mixed", "local"} {
			sel := []adminv1.ResourceSelection{{Kind: "Entry", Name: name, Revision: "old"}}
			if name == "mixed" {
				sel = append([]adminv1.ResourceSelection{{Kind: "BackendPool", Name: "pool", Revision: "old"}}, sel...)
			}
			resp := requestJSON(t, server.Handler(), http.MethodPost, path, "scoped", "", adminv1.ReleaseRequest{RequestID: "select-" + name, ReleaseGroup: "local", Selections: sel})
			if name == "local" {
				assertRejectedSelection(t, path, resp)
				continue
			}
			if name == "clean" {
				denial = resp.Body.String()
			}
			if resp.Code != http.StatusForbidden || resp.Body.String() != denial {
				t.Fatalf("%s %s: %d %s", path, name, resp.Code, resp.Body)
			}
		}
	}
}
