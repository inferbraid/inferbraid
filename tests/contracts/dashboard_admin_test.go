package contracts_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

func TestDashboardAdminDependencySelections(t *testing.T) {
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "contract.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	keys, err := credentials.NewEphemeralKeyProvider()
	if err != nil {
		t.Fatal(err)
	}
	server := admin.New(st, registry.New())
	server.Credentials = credentials.NewStore(st, keys)
	call := func(t *testing.T, method, path string, body any, status int, output any) {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), method, "/admin/v1"+path, bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer test-token")
		res := httptest.NewRecorder()
		server.Handler().ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s status=%d, want %d; body=%s", method, path, res.Code, status, res.Body)
		}
		if output != nil {
			if err := json.Unmarshal(res.Body.Bytes(), output); err != nil {
				t.Fatal(err)
			}
		}
	}
	const namespace = "/namespaces/test"
	call(t, http.MethodPut, namespace+"/entries/chat", adminv1.EntrySpec{
		ReleaseGroup: "blue", Protocol: adminv1.PluginMount{Active: "custom-protocol@v2"},
	}, http.StatusOK, nil)
	call(t, http.MethodPut, namespace+"/entries/chat/routes/mock-gpt", adminv1.ModelRouteSpec{
		Model: "mock-gpt", OperationID: "openai.chat",
		Targets: []adminv1.RouteTarget{{Pool: "test/pool", Weight: 100}},
	}, http.StatusOK, nil)
	call(t, http.MethodPut, namespace+"/pools/pool", adminv1.BackendPoolSpec{
		Kind: "self_hosted", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		CredentialRef: "test/mock-key", Capabilities: map[string]string{"operation": "openai.chat"},
		StaticEndpoints: []adminv1.Endpoint{{
			ID: "mock", Generation: "1", Address: "https://upstream.example.test", Selectable: true,
		}},
	}, http.StatusOK, nil)
	call(t, http.MethodPut, namespace+"/credentials/mock-key", adminv1.CredentialWrite{
		Material: []byte("fake-upstream-key"),
	}, http.StatusOK, nil)
	call(t, http.MethodPut, namespace+"/plugins/custom-protocol/versions/v2", adminv1.PluginVersionSpec{
		Category: "protocol", Carrier: "builtin", ImplementationID: "test/custom-protocol",
		Stages: []string{"Decode"},
	}, http.StatusOK, nil)

	var snapshot struct {
		Redacted  bool `json:"redacted"`
		Resources struct {
			Entries     []adminv1.Entry         `json:"entries"`
			Routes      []adminv1.ModelRoute    `json:"routes"`
			Pools       []adminv1.BackendPool   `json:"pools"`
			Credentials []adminv1.Credential    `json:"credentials"`
			Plugins     []adminv1.PluginVersion `json:"plugins"`
		} `json:"resources"`
	}
	call(t, http.MethodGet, "/snapshot", nil, http.StatusOK, &snapshot)
	resources := snapshot.Resources
	if snapshot.Redacted {
		t.Fatal("snapshot must not claim redaction of declaration content")
	}
	if len(resources.Entries) != 1 || len(resources.Routes) != 1 ||
		len(resources.Pools) != 1 || len(resources.Credentials) != 1 || len(resources.Plugins) != 1 {
		t.Fatal("snapshot did not return the publishable declaration set")
	}
	entry, route, pool := resources.Entries[0], resources.Routes[0], resources.Pools[0]
	credential, plugin := resources.Credentials[0], resources.Plugins[0]
	if entry.Spec.ReleaseGroup != "blue" || route.EntryID != entry.Meta.Name ||
		len(route.Spec.Targets) != 1 || route.Spec.Targets[0].Pool != "test/"+pool.Meta.Name ||
		pool.Spec.CredentialRef != "test/"+credential.Meta.Name ||
		entry.Spec.Protocol.Active != plugin.Meta.Name+"@"+plugin.Spec.Version {
		t.Fatal("snapshot omitted declaration dependency references")
	}

	selection := func(kind, name string, meta adminv1.ResourceMeta) adminv1.ResourceSelection {
		return adminv1.ResourceSelection{Namespace: meta.Namespace, Kind: kind, Name: name, Revision: meta.Revision}
	}
	request := adminv1.PreviewRequest{
		ReleaseGroup: "blue",
		Selections: []adminv1.ResourceSelection{
			selection("entry", entry.Meta.Name, entry.Meta),
			selection("route", route.Meta.Name, route.Meta),
			selection("pool", pool.Meta.Name, pool.Meta),
			selection("credential", credential.Meta.Name, credential.Meta),
			selection("plugin", plugin.Meta.Name+"@"+plugin.Spec.Version, plugin.Meta),
		},
	}
	var response adminv1.PreviewResponse
	call(t, http.MethodPost, "/releases/preview", request, http.StatusOK, &response)
	if len(response.Plan.SelectedDeclarations) != 5 ||
		len(response.Plan.CredentialVersions) != 1 || response.Plan.CredentialVersions[0].Name != credential.Meta.Name ||
		!slices.ContainsFunc(response.Plan.PluginVersions, func(pinned planv1.PinnedPluginVersion) bool {
			return pinned.Name == plugin.Meta.Name && pinned.Version == plugin.Spec.Version
		}) {
		t.Fatalf("preview did not pin the scoped declarations: %+v", response.Plan)
	}

	for _, tt := range []struct {
		name  string
		index int
		field string
	}{
		{name: "credential", index: 3, field: "spec.credentialRef"},
		{name: "plugin", index: 4, field: "spec.protocol"},
	} {
		t.Run("rejects missing "+tt.name, func(t *testing.T) {
			missing := request
			missing.Selections = slices.Delete(slices.Clone(request.Selections), tt.index, tt.index+1)
			var rejected adminv1.APIError
			call(t, http.MethodPost, "/releases/preview", missing, http.StatusUnprocessableEntity, &rejected)
			if rejected.Code != adminv1.ErrorDependencyUnsatisfied || len(rejected.Issues) != 1 ||
				rejected.Issues[0].FieldPath != tt.field {
				t.Fatalf("missing dependency error = %+v", rejected)
			}
		})
	}
}
