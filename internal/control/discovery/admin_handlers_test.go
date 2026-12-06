package discovery_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
)

func TestAdminDiscoveryHandlersBindingsInventoryAndObservation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "discovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	authority := discovery.NewAuthority(st, discovery.Options{})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "pool-1", BindingID: "binding-1"}
	if err := authority.CreateBinding(ctx, key, discovery.Definition{Source: "k8s.service"}); err != nil {
		t.Fatal(err)
	}

	handlers := &discovery.AdminHandlers{
		Authority: authority, Store: st,
		Authorize: func(w http.ResponseWriter, r *http.Request, permission, namespace string) (discovery.AdminGrant, bool) {
			if r.Header.Get("Authorization") != "Bearer admin" {
				w.WriteHeader(http.StatusUnauthorized)
				return discovery.AdminGrant{}, false
			}
			if permission != adminv1.PermissionDiscoveryRead && permission != adminv1.PermissionDiscoveryWrite &&
				permission != adminv1.PermissionObservationClaim {
				w.WriteHeader(http.StatusForbidden)
				return discovery.AdminGrant{}, false
			}
			return discovery.AdminGrant{Subject: "fixture-operator"}, namespace == "default"
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/v1/namespaces/{ns}/discovery/bindings", handlers.HandleListBindings)
	mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/writer", handlers.HandleSetWriter)
	mux.HandleFunc("PUT /admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/endpoints", handlers.HandleReplaceEndpoints)
	mux.HandleFunc("POST /admin/v1/namespaces/{ns}/discovery/bindings/{bindingId}/observations", handlers.HandleClaimObservation)

	unauth := httptest.NewRecorder()
	mux.ServeHTTP(unauth, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/namespaces/default/discovery/bindings", nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d", unauth.Code)
	}

	list := doDiscoveryRequest(t, mux, http.MethodGet, "/admin/v1/namespaces/default/discovery/bindings?poolUid=pool-1", nil)
	var bindings struct {
		Bindings []adminv1.DiscoveryBinding `json:"bindings"`
	}
	decodeDiscoveryResponse(t, list, &bindings)
	if len(bindings.Bindings) != 1 || bindings.Bindings[0].BindingID != "binding-1" {
		t.Fatalf("bindings = %#v", bindings.Bindings)
	}

	writer := doDiscoveryRequest(t, mux, http.MethodPut,
		"/admin/v1/namespaces/default/discovery/bindings/binding-1/writer", adminv1.SetWriterRequest{
			PoolUID: "pool-1", ExpectedGeneration: "0", WriterID: "operator-1",
		})
	var binding adminv1.DiscoveryBinding
	decodeDiscoveryResponse(t, writer, &binding)
	if binding.WriterGeneration != "1" {
		t.Fatalf("writer generation = %q", binding.WriterGeneration)
	}

	endpoints := []adminv1.Endpoint{{ID: "ep-1", Generation: "g1", Address: "http://127.0.0.1:8000"}}
	replace := doDiscoveryRequest(t, mux, http.MethodPut,
		"/admin/v1/namespaces/default/discovery/bindings/binding-1/endpoints", adminv1.ReplaceEndpointsRequest{
			PoolUID: "pool-1", WriterGeneration: "1", InventoryVersion: "2", Endpoints: endpoints,
		})
	var inventory adminv1.EndpointInventory
	decodeDiscoveryResponse(t, replace, &inventory)
	if inventory.InventoryVersion != "2" || len(inventory.Endpoints) != 1 || inventory.Endpoints[0].Generation != "g1" {
		t.Fatalf("inventory = %#v", inventory)
	}

	if err := authority.RegisterRefresh(ctx, key, discovery.RefreshRegistration{
		RefreshID: "refresh-1", InstanceID: "dp-1", SessionGeneration: "session-1",
	}); err != nil {
		t.Fatal(err)
	}
	claim := doDiscoveryRequest(t, mux, http.MethodPost,
		"/admin/v1/namespaces/default/discovery/bindings/binding-1/observations", adminv1.ClaimObservationRequest{
			PoolUID: "pool-1", WriterGeneration: "1", RequestID: "claim-1",
		})
	var observation adminv1.ObservationClaim
	decodeDiscoveryResponse(t, claim, &observation)
	if observation.RoundID == "" || len(observation.RefreshIDs) != 1 || observation.RefreshIDs[0] != "refresh-1" {
		t.Fatalf("observation claim = %#v", observation)
	}

	stale := doDiscoveryRequest(t, mux, http.MethodPut,
		"/admin/v1/namespaces/default/discovery/bindings/binding-1/endpoints", adminv1.ReplaceEndpointsRequest{
			PoolUID: "pool-1", WriterGeneration: "9", InventoryVersion: "3", Endpoints: endpoints,
		})
	if stale.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale writer status = %d", stale.Code)
	}
}

func doDiscoveryRequest(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequestWithContext(t.Context(), method, path, reader)
	request.Header.Set("Authorization", "Bearer admin")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func decodeDiscoveryResponse(t *testing.T, response *httptest.ResponseRecorder, out any) {
	t.Helper()
	if response.Code < http.StatusOK || response.Code >= http.StatusMultipleChoices {
		t.Fatalf("unexpected status %d: %s", response.Code, response.Body.String())
	}
	if err := json.Unmarshal(response.Body.Bytes(), out); err != nil {
		t.Fatalf("decode response: %v (%s)", err, response.Body.String())
	}
}
