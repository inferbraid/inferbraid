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
		var input struct {
			adminv1.EntrySpec
			AuthMode json.RawMessage `json:"authMode"`
		}
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil {
			t.Errorf("decode request: %v", err)
		}
		var mode string
		if input.PrimaryAuth == nil {
			if input.AuthMode != nil {
				t.Errorf("legacy PutEntry must omit authMode, got %s", input.AuthMode)
			}
		} else if err := json.Unmarshal(input.AuthMode, &mode); err != nil || mode != "public" || input.PrimaryAuth.Active != "api-key@builtin" {
			t.Errorf("public write must include mode and primary authentication: mode=%s, primaryAuth=%+v, err=%v",
				input.AuthMode, input.PrimaryAuth, err)
		}
		_ = json.NewEncoder(w).Encode(adminv1.Entry{
			Meta:     adminv1.ResourceMeta{Namespace: "team a", Name: "chat/prod", Revision: "rev-2"},
			Spec:     input.EntrySpec,
			AuthMode: mode,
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
	got, err = client.PutEntryWithAuthMode(t.Context(), "team a", "chat/prod", "rev-1", adminv1.EntrySpec{
		Listener: "public", PrimaryAuth: &adminv1.PluginMount{Active: "api-key@builtin"},
	}, "public")
	if err != nil || got.AuthMode != "public" {
		t.Fatalf("explicit PutEntry() = %#v, %v", got, err)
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

func TestInventoryContractAndScopedLookup(t *testing.T) {
	const group = "group + &?"
	const id = "original/key +?"
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"initial", `{"writerGeneration":1,"baseRevision":"","objects":[]}`, true},
		{"missing epoch", `{"baseRevision":"","objects":[]}`, false},
		{"zero epoch", `{"writerGeneration":0,"baseRevision":"","objects":[]}`, false},
		{"missing objects", `{"writerGeneration":1,"baseRevision":""}`, false},
		{"missing base", `{"writerGeneration":1,"objects":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("releaseGroup") != group || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Error("unscoped request")
				}
				switch r.URL.Path {
				case "/admin/v1/release-inventory":
					_, _ = w.Write([]byte(tc.body))
				case "/admin/v1/release-requests":
					if r.URL.Query().Get("requestId") != id {
						t.Error("changed request identity")
					}
					_, _ = w.Write([]byte(`{"id":"server-assigned","requestId":"original/key +?","releaseGroup":"group + &?"}`))
				default:
					t.Errorf("unexpected request %s", r.URL)
				}
			}))
			defer server.Close()
			client, err := adminclient.New(adminclient.Config{Endpoint: server.URL, BearerToken: "fixture-token"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.GetReleaseInventory(t.Context(), group)
			if (err == nil) != tc.valid {
				t.Fatalf("inventory validity: %v", err)
			}
			if tc.valid {
				release, err := client.GetReleaseByRequest(t.Context(), group, id)
				if err != nil || release.ID != "server-assigned" || release.RequestID != id || release.ReleaseGroup != group {
					t.Fatalf("lookup: %+v %v", release, err)
				}
			}
		})
	}
}
