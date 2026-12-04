package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/inferbraid/inferbraid/internal/control/admin"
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
