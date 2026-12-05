package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/dashboard"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
)

func TestAdminSessionCookieLifecycle(t *testing.T) {
	t.Parallel()
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })

	const customToken = "fake-session-admin-token"
	server := admin.New(st, nil)
	handler := newAdminSurfaceWithOptions(server, server.Handler(), customToken, "", true, true)

	// Unauthenticated probe fails.
	probeReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, adminSessionPath, nil)
	probeResp := httptest.NewRecorder()
	handler.ServeHTTP(probeResp, probeReq)
	if probeResp.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET session = %d, want 401", probeResp.Code)
	}

	// Wrong token is rejected.
	badReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, adminSessionPath, strings.NewReader(`{"token":"wrong"}`))
	badResp := httptest.NewRecorder()
	handler.ServeHTTP(badResp, badReq)
	if badResp.Code != http.StatusUnauthorized {
		t.Fatalf("bad token POST session = %d, want 401", badResp.Code)
	}

	// Valid token issues an opaque HttpOnly SameSite=Strict cookie.
	loginReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, adminSessionPath, strings.NewReader(`{"token":"`+customToken+`"}`))
	loginResp := httptest.NewRecorder()
	handler.ServeHTTP(loginResp, loginReq)
	if loginResp.Code != http.StatusOK {
		t.Fatalf("valid POST session = %d: %s", loginResp.Code, loginResp.Body.String())
	}
	cookies := loginResp.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != adminSessionCookieName {
		t.Fatalf("cookies = %#v, want single %s cookie", cookies, adminSessionCookieName)
	}
	sessionCookie := cookies[0]
	if !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie flags insecure: HttpOnly=%v SameSite=%v", sessionCookie.HttpOnly, sessionCookie.SameSite)
	}
	if strings.Contains(sessionCookie.Value, customToken) {
		t.Fatal("session cookie leaked raw admin token")
	}

	// GET snapshot works with cookie only (no Authorization header).
	snapReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/snapshot", nil)
	snapReq.AddCookie(sessionCookie)
	snapResp := httptest.NewRecorder()
	handler.ServeHTTP(snapResp, snapReq)
	if snapResp.Code != http.StatusOK {
		t.Fatalf("cookie GET snapshot = %d: %s", snapResp.Code, snapResp.Body.String())
	}

	// State-changing request with cookie requires CSRF header.
	noCsrfReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/admin/v1/releases/preview", bytes.NewReader([]byte(`{}`)))
	noCsrfReq.AddCookie(sessionCookie)
	noCsrfResp := httptest.NewRecorder()
	handler.ServeHTTP(noCsrfResp, noCsrfReq)
	if noCsrfResp.Code != http.StatusForbidden {
		t.Fatalf("cookie POST without CSRF header = %d, want 403", noCsrfResp.Code)
	}

	// Logout invalidates the session.
	logoutReq := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, adminSessionPath, nil)
	logoutReq.AddCookie(sessionCookie)
	logoutReq.Header.Set(adminSessionHeaderName, "1")
	logoutResp := httptest.NewRecorder()
	handler.ServeHTTP(logoutResp, logoutReq)
	if logoutResp.Code != http.StatusNoContent {
		t.Fatalf("DELETE session = %d, want 204", logoutResp.Code)
	}

	afterReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/snapshot", nil)
	afterReq.AddCookie(sessionCookie)
	afterResp := httptest.NewRecorder()
	handler.ServeHTTP(afterResp, afterReq)
	if afterResp.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cookie GET snapshot = %d, want 401", afterResp.Code)
	}
}

func TestDashboardEmbedAndOverride(t *testing.T) {
	t.Parallel()
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	server := admin.New(st, nil)

	// Override directory always serves its own index.html.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>override</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	overrideHandler := newAdminSurfaceWithOptions(server, server.Handler(), "test-token", dir, false, false)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	resp := httptest.NewRecorder()
	overrideHandler.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), "override") {
		t.Fatalf("override GET / = %d %q", resp.Code, resp.Body.String())
	}

	// Disabling dashboard suppresses root SPA even when embedded assets exist.
	disabledHandler := newAdminSurfaceWithOptions(server, server.Handler(), "test-token", "", true, false)
	req2 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	resp2 := httptest.NewRecorder()
	disabledHandler.ServeHTTP(resp2, req2)
	if resp2.Code == http.StatusOK && strings.Contains(resp2.Body.String(), "<!doctype html>") {
		t.Fatalf("disabled dashboard still served HTML: %d", resp2.Code)
	}

	// When embedded dist is built, empty dashboardDir serves embedded SPA.
	if _, hasEmbedded := dashboard.Assets(); hasEmbedded {
		embeddedHandler := newAdminSurfaceWithOptions(server, server.Handler(), "test-token", "", false, false)
		req3 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		resp3 := httptest.NewRecorder()
		embeddedHandler.ServeHTTP(resp3, req3)
		if resp3.Code != http.StatusOK || !strings.Contains(resp3.Body.String(), "InferBraid Dashboard") {
			t.Fatalf("embedded GET / = %d %q", resp3.Code, resp3.Body.String())
		}
	}
}

func TestSameHostCORS(t *testing.T) {
	t.Parallel()
	called := false
	handler := withSameHostCORS(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))

	// Same-host cross-port preflight is answered directly.
	pre := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "http://192.0.2.10:18080/v1/chat/completions", nil)
	pre.Host = "192.0.2.10:18080"
	pre.Header.Set("Origin", "http://192.0.2.10:19090")
	preResp := httptest.NewRecorder()
	handler.ServeHTTP(preResp, pre)
	if preResp.Code != http.StatusNoContent {
		t.Fatalf("same-host OPTIONS = %d, want 204", preResp.Code)
	}
	if got := preResp.Header().Get("Access-Control-Allow-Origin"); got != "http://192.0.2.10:19090" {
		t.Fatalf("ACAO = %q", got)
	}
	if called {
		t.Fatal("preflight should not invoke downstream handler")
	}

	// Foreign origin gets no CORS header.
	foreign := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://192.0.2.10:18080/v1/chat/completions", nil)
	foreign.Host = "192.0.2.10:18080"
	foreign.Header.Set("Origin", "https://evil.example.test")
	foreignResp := httptest.NewRecorder()
	handler.ServeHTTP(foreignResp, foreign)
	if got := foreignResp.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("foreign origin received ACAO = %q", got)
	}
	if !called {
		t.Fatal("POST should pass through to handler")
	}
}
