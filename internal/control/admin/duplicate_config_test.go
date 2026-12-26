package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestRejectDuplicateMountDeclarations(t *testing.T) {
	server := admin.New(openStore(t), registry.New())
	server.Tokens["operator"] = admin.OperatorTokenGrant()
	const ns = "/admin/v1/namespaces/default"
	for _, tc := range []struct{ path, body string }{
		{"/entries/chat", `{"primaryAuth":{"active":"api-key@builtin","config":{"keys":{"private-key":"a","private-key":"b"}}}}`},
		{"/entries/chat/routes/model", `{"requestAdmitPipeline":[{"config":{"nested":[{"private-key":1,"private-\u006bey":2}]}}]}`},
		{"/pools/pool", `{"l2Pipeline":{"score":[{"config":{},"\u0063onfig":{}}]}}`},
	} {
		for _, token := range []string{"test-token", "operator"} {
			var headers map[string]string
			if token == "operator" {
				headers = map[string]string{adminv1.HeaderSourceKind: adminv1.SourceKindCRD, adminv1.HeaderSourceExternalID: "fixture-uid"}
			}
			resp := requestJSONHeaders(t, server.Handler(), http.MethodPut, ns+tc.path, token, "", json.RawMessage(tc.body), headers)
			if resp.Code != http.StatusBadRequest || !bytes.Contains(resp.Body.Bytes(), []byte("duplicate JSON")) || bytes.Contains(resp.Body.Bytes(), []byte("private-key")) {
				t.Fatalf("%s PUT %s: %d %s", token, tc.path, resp.Code, resp.Body)
			}
			got := requestJSON(t, server.Handler(), http.MethodGet, ns+tc.path, token, "", nil)
			if got.Code != http.StatusNotFound {
				t.Fatalf("draft persisted: %d", got.Code)
			}
		}
	}
	good := json.RawMessage(`{"l2Pipeline":{"score":[{"config":{"x":[{"x":9007199254740993},{"x":1}]}}]}}`)
	putRevision(t, server.Handler(), ns+"/pools/pool", good)
	got := requestJSON(t, server.Handler(), http.MethodGet, ns+"/pools/pool", "test-token", "", nil)
	if got.Code != http.StatusOK || !bytes.Contains(got.Body.Bytes(), []byte("9007199254740993")) {
		t.Fatalf("config changed: %s", got.Body)
	}
}

type ambiguousVersion struct{}

func (ambiguousVersion) ReadDeclarationVersion(_ context.Context, key store.Key, revision string) (store.Object, error) {
	return store.Object{Key: key, Revision: revision, Payload: []byte(`{"spec":{"protocol":{"config":{"x":1,"x":2}}}}`)}, nil
}

func TestRejectAmbiguousHistoricalSelection(t *testing.T) {
	server := admin.New(openStore(t), registry.New())
	server.DeclarationVersions = ambiguousVersion{}
	server.ReleaseSubmitter = &fakeSubmitter{}
	for _, path := range []string{"/admin/v1/releases/preview", "/admin/v1/releases"} {
		resp := requestJSON(t, server.Handler(), http.MethodPost, path, "test-token", "", adminv1.ReleaseRequest{
			RequestID: "legacy", ReleaseGroup: "local", Selections: []adminv1.ResourceSelection{{Kind: "BackendPool", Name: "pool", Revision: "old"}},
		})
		if resp.Code != http.StatusBadRequest || !bytes.Contains(resp.Body.Bytes(), []byte("duplicate JSON")) {
			t.Fatalf("%s: %d %s", path, resp.Code, resp.Body)
		}
	}
}
