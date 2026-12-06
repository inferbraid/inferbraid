package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

func TestHealthAndVersion(t *testing.T) {
	t.Parallel()
	s := admin.New(nil, registry.New())
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("healthz status = %d", rr.Code)
	}

	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/admin/v1/version", nil)
	rr = httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("version status = %d", rr.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["version"] == "" {
		t.Fatal("expected version")
	}
}

func TestAdminDiscoveryRoutesUseServerAuthorization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "admin-discovery.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })

	authority := discovery.NewAuthority(st, discovery.Options{})
	key := discovery.BindingKey{Namespace: "default", PoolUID: "pool-1", BindingID: "binding-1"}
	if err := authority.CreateBinding(ctx, key, discovery.Definition{Source: "k8s.service"}); err != nil {
		t.Fatal(err)
	}
	server := admin.New(st, nil)
	server.DiscoveryAuthority = authority

	list := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/admin/v1/namespaces/default/discovery/bindings?poolUid=pool-1", nil)
	list.Header.Set("Authorization", "Bearer test-token")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, list)
	if response.Code != http.StatusOK {
		t.Fatalf("list bindings status = %d: %s", response.Code, response.Body.String())
	}
	var listed struct {
		Bindings []adminv1.DiscoveryBinding `json:"bindings"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Bindings) != 1 || listed.Bindings[0].BindingID != "binding-1" {
		t.Fatalf("bindings = %#v", listed.Bindings)
	}

	ack := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/admin/v1/namespaces/default/discovery/bindings/binding-1/observations/ack",
		bytes.NewBufferString(`{}`))
	ack.Header.Set("Authorization", "Bearer test-token")
	response = httptest.NewRecorder()
	server.Handler().ServeHTTP(response, ack)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("ack route status = %d: %s", response.Code, response.Body.String())
	}

	server.Tokens["reader"] = admin.TokenGrant{
		Permissions: map[string]bool{adminv1.PermissionEntryRead: true},
	}
	forbidden := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/admin/v1/namespaces/default/discovery/bindings", nil)
	forbidden.Header.Set("Authorization", "Bearer reader")
	response = httptest.NewRecorder()
	server.Handler().ServeHTTP(response, forbidden)
	if response.Code != http.StatusForbidden {
		t.Fatalf("unprivileged status = %d", response.Code)
	}
}

func TestHandlePluginsReturnsBuiltinCatalogMetadata(t *testing.T) {
	t.Parallel()
	reg := registry.New()
	if err := builtin.RegisterAll(reg); err != nil {
		t.Fatal(err)
	}
	s := admin.New(nil, reg)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/admin/v1/plugins", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("plugins status = %d: %s", rr.Code, rr.Body.String())
	}
	var payload struct {
		Plugins []struct {
			Key         string   `json:"key"`
			Category    string   `json:"category"`
			Stages      []string `json:"stages"`
			Publishable bool     `json:"publishable"`
			State       string   `json:"state"`
			Note        string   `json:"note"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Plugins) == 0 {
		t.Fatal("expected registered built-in plugins")
	}
	var sawAPIKey, sawRegisteredOnly bool
	for _, p := range payload.Plugins {
		if p.Key == "api-key@builtin" {
			sawAPIKey = true
			if !p.Publishable || p.State != "executable" || len(p.Stages) == 0 {
				t.Fatalf("api-key@builtin metadata = %+v", p)
			}
		}
		if !p.Publishable && p.State == "registered" {
			sawRegisteredOnly = true
		}
	}
	if !sawAPIKey {
		t.Fatal("expected api-key@builtin in /admin/v1/plugins response")
	}
	if !sawRegisteredOnly {
		t.Fatal("expected at least one registered-only built-in plugin")
	}
}
