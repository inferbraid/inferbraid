package admin_test

import (
	"encoding/json"
	"net/http"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestExternalPoolDeclarationRequiresOneHTTPSStaticEndpoint(t *testing.T) {
	server := admin.New(openStore(t), nil).Handler()
	const path = "/admin/v1/namespaces/default/pools/external"
	endpoint := adminv1.Endpoint{ID: "one", Generation: "1", Address: "https://models.example.test/api", Selectable: true}
	for _, tt := range []struct {
		name   string
		change func(*adminv1.BackendPoolSpec)
		field  string
	}{
		{"missing", func(spec *adminv1.BackendPoolSpec) { spec.StaticEndpoints = nil }, "spec.staticEndpoints"},
		{"multiple", func(spec *adminv1.BackendPoolSpec) {
			spec.StaticEndpoints = append(spec.StaticEndpoints, adminv1.Endpoint{ID: "disabled", Address: endpoint.Address})
		}, "spec.staticEndpoints"},
		{"HTTP", func(spec *adminv1.BackendPoolSpec) {
			spec.StaticEndpoints[0].Address = "http://models.example.test"
		}, "spec.staticEndpoints[0].address"},
		{"discovery", func(spec *adminv1.BackendPoolSpec) {
			spec.Discovery = &adminv1.DiscoverySpec{Source: "example"}
		}, "spec.discovery"},
		{"L2", func(spec *adminv1.BackendPoolSpec) {
			spec.L2Pipeline.Score = []adminv1.PluginMount{{Active: "least-request@builtin"}}
		}, "spec.l2Pipeline"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			spec := adminv1.BackendPoolSpec{Kind: "external", StaticEndpoints: []adminv1.Endpoint{endpoint}}
			tt.change(&spec)
			response := requestJSON(t, server, http.MethodPut, path, "test-token", "", spec)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("PUT status %d: %s", response.Code, response.Body)
			}
			var rejected adminv1.APIError
			decodeResponse(t, response, &rejected)
			if len(rejected.Issues) != 1 || rejected.Issues[0].FieldPath != tt.field {
				t.Fatalf("invalid pool issues = %+v, want %s", rejected.Issues, tt.field)
			}
			read := requestJSON(t, server, http.MethodGet, path, "test-token", "", nil)
			if read.Code != http.StatusNotFound {
				t.Fatalf("rejected draft was persisted: %d %s", read.Code, read.Body)
			}
		})
	}
	putRevision(t, server, path, adminv1.BackendPoolSpec{
		Kind: "external", StaticEndpoints: []adminv1.Endpoint{endpoint},
	})
}

func TestPublishRejectsPreviouslyStoredMultiEndpointExternalPool(t *testing.T) {
	st := openStore(t)
	server := admin.New(st, nil)
	submitter := &fakeSubmitter{}
	server.ReleaseSubmitter = submitter
	handler := server.Handler()
	const ns = "/admin/v1/namespaces/default"
	chat := adminv1.PluginMount{Active: "openai-chat@builtin"}
	entry := putRevision(t, handler, ns+"/entries/chat", adminv1.EntrySpec{
		ReleaseGroup: "group", Listener: "data", Host: "chat.example.test", PathPrefix: "/",
		MatchMode: "by_model", Protocol: chat,
	})
	route := putRevision(t, handler, ns+"/entries/chat/routes/model", adminv1.ModelRouteSpec{
		Model: "model", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{{Pool: "old", Weight: 100}},
	})
	pool := adminv1.BackendPool{
		Meta: adminv1.ResourceMeta{Namespace: "default", Name: "old", UID: "old-pool", Revision: "old-revision"},
		Spec: adminv1.BackendPoolSpec{
			Kind: "external", Protocol: chat, UpstreamAuth: "none",
			StaticEndpoints: []adminv1.Endpoint{
				{ID: "one", Address: "https://one.example.test", Selectable: true},
				{ID: "two", Address: "https://two.example.test", Selectable: true},
			},
		},
	}
	raw, err := json.Marshal(pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Txn(t.Context(), func(tx store.Txn) error {
		return tx.Put(t.Context(), store.Object{
			Key:      store.Key{Namespace: "default", Kind: "BackendPool", Name: "old"},
			Revision: pool.Meta.Revision, Payload: raw,
		}, "")
	}); err != nil {
		t.Fatal(err)
	}
	response := requestJSON(t, handler, http.MethodPost, "/admin/v1/releases", "test-token", "",
		adminv1.ReleaseRequest{ReleaseGroup: "group", RequestID: "old-pool", Selections: []adminv1.ResourceSelection{
			{Kind: "Entry", Name: "chat", Revision: entry},
			{Kind: "ModelRoute", Name: "model", Revision: route},
			{Kind: "BackendPool", Name: "old", Revision: pool.Meta.Revision},
		}})
	var rejected adminv1.APIError
	decodeResponse(t, response, &rejected)
	if response.Code != http.StatusUnprocessableEntity || len(rejected.Issues) != 1 ||
		rejected.Issues[0].FieldPath != "spec.staticEndpoints" || submitter.calls != 0 {
		t.Fatalf("publish status=%d issues=%+v submissions=%d", response.Code, rejected.Issues, submitter.calls)
	}
}
