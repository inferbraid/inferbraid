package adminclient_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
)

func TestPutEntryUsesAdminContractAndBearerIdentity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("method = %s, want PUT", r.Method)
		}
		if r.URL.EscapedPath() != "/admin/v1/namespaces/team%20a/entries/chat%2Fprod" {
			t.Errorf("path = %q", r.URL.EscapedPath())
		}
		if got := r.Header.Get("Authorization"); got != "Bearer operator-token" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("If-Match"); got != "rev-1" {
			t.Errorf("If-Match = %q", got)
		}
		var spec adminv1.EntrySpec
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(adminv1.Entry{
			Meta: adminv1.ResourceMeta{Namespace: "team a", Name: "chat/prod", Revision: "rev-2"},
			Spec: spec,
		})
	}))
	defer server.Close()

	client, err := adminclient.New(adminclient.Config{
		Endpoint:    server.URL,
		BearerToken: "operator-token",
	})
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	got, err := client.PutEntry(
		context.Background(),
		"team a",
		"chat/prod",
		"rev-1",
		adminv1.EntrySpec{Listener: "public"},
	)
	if err != nil {
		t.Fatalf("PutEntry() error: %v", err)
	}
	if got.Meta.Revision != "rev-2" || got.Spec.Listener != "public" {
		t.Fatalf("PutEntry() = %#v", got)
	}
}

func TestDiscoveryClientUsesAuthoritativeAdminPaths(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/namespaces/default/discovery/bindings":
			if r.URL.Query().Get("poolUid") != "pool-1" {
				t.Errorf("poolUid = %q", r.URL.Query().Get("poolUid"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"bindings": []adminv1.DiscoveryBinding{{Namespace: "default", PoolUID: "pool-1", BindingID: "binding-1"}},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/admin/v1/namespaces/default/discovery/bindings/binding-1/writer":
			_ = json.NewEncoder(w).Encode(adminv1.DiscoveryBinding{WriterGeneration: "1"})
		case r.Method == http.MethodPut && r.URL.Path == "/admin/v1/namespaces/default/discovery/bindings/binding-1/endpoints":
			_ = json.NewEncoder(w).Encode(adminv1.EndpointInventory{InventoryVersion: "2"})
		case r.Method == http.MethodPost && r.URL.Path == "/admin/v1/namespaces/default/discovery/bindings/binding-1/observations":
			_ = json.NewEncoder(w).Encode(adminv1.ObservationClaim{RoundID: "round-1"})
		case r.Method == http.MethodPost && r.URL.Path == "/admin/v1/namespaces/default/discovery/bindings/binding-1/observations/ack":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"inventory": adminv1.EndpointInventory{InventoryVersion: "3"},
			})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := adminclient.New(adminclient.Config{Endpoint: server.URL, BearerToken: "operator-token"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	bindings, err := client.Discovery().ListDiscoveryBindings(ctx, "default", "pool-1", "")
	if err != nil || len(bindings) != 1 {
		t.Fatalf("ListDiscoveryBindings = %#v, %v", bindings, err)
	}
	if _, err := client.Discovery().SetDiscoveryWriter(ctx, "default", "binding-1", adminv1.SetWriterRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Discovery().ReplaceEndpoints(ctx, "default", "binding-1", adminv1.ReplaceEndpointsRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Discovery().ClaimObservation(ctx, "default", "binding-1", adminv1.ClaimObservationRequest{}); err != nil {
		t.Fatal(err)
	}
	inventory, err := client.Discovery().AcknowledgeObservation(ctx, "default", "binding-1", adminclient.ObservationResult{})
	if err != nil || inventory.InventoryVersion != "3" {
		t.Fatalf("AcknowledgeObservation = %#v, %v", inventory, err)
	}
}

func TestClientReturnsStructuredAdminError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPreconditionFailed)
		_ = json.NewEncoder(w).Encode(adminv1.APIError{
			Code:    adminv1.ErrorPreconditionMismatch,
			Message: "revision mismatch",
			Status:  http.StatusPreconditionFailed,
		})
	}))
	defer server.Close()

	client, err := adminclient.New(adminclient.Config{Endpoint: server.URL})
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	_, err = client.PutPool(context.Background(), "default", "pool", "old", adminv1.BackendPoolSpec{})
	if !adminv1.IsCode(err, adminv1.ErrorPreconditionMismatch) {
		t.Fatalf("PutPool() error = %v", err)
	}
}

func TestNewRejectsNonHTTPControlPlaneEndpoint(t *testing.T) {
	if _, err := adminclient.New(adminclient.Config{Endpoint: "file:///tmp/admin.sock"}); err == nil {
		t.Fatal("New() accepted non-HTTP endpoint")
	}
}
