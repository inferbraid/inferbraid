package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/internal/control/admin"
)

func TestReadAdminTokenFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "admin.token")
	if err := os.WriteFile(path, []byte("  file-token\n\t"), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := ReadAdminTokenFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if token != "file-token" {
		t.Fatalf("token = %q, want trimmed file-token", token)
	}
	if _, err := ReadAdminTokenFile(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing token file must fail")
	}
	empty := filepath.Join(dir, "empty.token")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAdminTokenFile(empty); err == nil {
		t.Fatal("empty token file must fail")
	}
}

func TestValidateAdminTokenStrict(t *testing.T) {
	t.Parallel()
	if err := ValidateAdminToken(localAdminToken, false); err != nil {
		t.Fatalf("development default must remain available: %v", err)
	}
	if err := ValidateAdminToken(localAdminToken, true); err == nil {
		t.Fatal("production must reject the development token")
	}
	if err := ValidateAdminToken("", true); err == nil {
		t.Fatal("production must reject an empty token")
	}
	if err := ValidateAdminToken("random-token", true); err != nil {
		t.Fatalf("production rejected an explicit token: %v", err)
	}
}

func TestAdminListenDefaultsByMode(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ mode, address string }{
		{"", "127.0.0.1:9090"},
		{"merged", "127.0.0.1:9090"},
		{"cp", ":9090"},
	} {
		options := ServeOptions{Mode: tt.mode}
		if err := configureAdminSecurity(&options); err != nil {
			t.Fatal(err)
		}
		if options.AdminListen != tt.address {
			t.Errorf("%q default Admin listener = %q, want %q", tt.mode, options.AdminListen, tt.address)
		}
	}
}

func TestStrictAdminProtectsInformationalRoutes(t *testing.T) {
	server := admin.New(nil, nil)
	handler := mergedAdminAuthorization(server, server.Handler(), "file-token", true)
	for _, path := range []string{
		"/admin/v1/version",
		"/admin/v1/plugins",
		"/admin/v1/status",
		"/admin/v1/snapshot",
		"/admin/v1/diagnostics/explain",
	} {
		t.Run(path, func(t *testing.T) {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated status = %d, want 401", response.Code)
			}
			request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
			request.Header.Set("Authorization", "Bearer file-token")
			response = httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code == http.StatusUnauthorized {
				t.Fatal("authenticated request was still rejected")
			}
		})
	}

	for _, path := range []string{"/healthz", "/readyz"} {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		want := http.StatusOK
		if path == "/readyz" {
			want = http.StatusServiceUnavailable
		}
		if response.Code != want {
			t.Fatalf("%s status = %d, want %d", path, response.Code, want)
		}
		body := response.Body.String()
		if !strings.Contains(body, `"status"`) || strings.Contains(body, "store") || strings.Contains(body, "revision") {
			t.Fatalf("%s returned more than minimal state: %s", path, body)
		}
	}
}
