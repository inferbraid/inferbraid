package app

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	storeapi "github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestProductionRejectsDemoProxy(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := Serve(ctx, ServeOptions{
		Production: true,
		AdminToken: "fixture-admin",
		StoreDSN:   "sqlite://:memory:",
		Listen:     "127.0.0.1:0",
		Upstream:   "https://model.example.test",
	})
	if err == nil || err.Error() != "--upstream is only supported in merged development mode" {
		t.Fatalf("production demo proxy: %v", err)
	}
}

func TestMergedAdminToken(t *testing.T) {
	t.Parallel()
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })

	const custom = "fake-custom-admin"
	for _, tt := range []struct {
		name       string
		configured string
		token      string
		path       string
		want       int
	}{
		{"default grant", "", "test-token", "/admin/v1/snapshot", http.StatusOK},
		{"default requires token for protected route", "", "", "/admin/v1/snapshot", http.StatusUnauthorized},
		{"default keeps local status", "", "", "/admin/v1/status", http.StatusOK},
		{"custom grant", custom, custom, "/admin/v1/snapshot", http.StatusOK},
		{"custom replaces default", custom, "test-token", "/admin/v1/snapshot", http.StatusUnauthorized},
		{"custom status", custom, custom, "/admin/v1/status", http.StatusOK},
		{"custom status rejects default", custom, "test-token", "/admin/v1/status", http.StatusUnauthorized},
		{"custom status rejects missing bearer", custom, "", "/admin/v1/status", http.StatusUnauthorized},
		{"health remains public", custom, "", "/healthz", http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := admin.New(st, nil)
			handler := mergedAdminAuthorization(server, server.Handler(), tt.configured, false)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tt.path, nil)
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != tt.want {
				t.Fatalf("status = %d, want %d", resp.Code, tt.want)
			}
		})
	}
}

func TestAdminReadyzTracksStoreWithoutDashboard(t *testing.T) {
	st, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	probed := &readinessStore{Store: st}

	for _, strict := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "strict"}[strict], func(t *testing.T) {
			server := admin.New(probed, nil)
			handler := newAdminSurfaceWithOptions(server, server.Handler(), "file-token", "", false, strict)

			assertReady := func(want int) {
				t.Helper()
				request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != want {
					t.Fatalf("readyz status = %d, want %d: %s", response.Code, want, response.Body.String())
				}
			}

			probed.fail.Store(true)
			assertReady(http.StatusServiceUnavailable)
			probed.fail.Store(false)
			assertReady(http.StatusOK)
			probed.fail.Store(true)
			assertReady(http.StatusServiceUnavailable)
		})
	}
}

type readinessStore struct {
	storeapi.Store
	fail atomic.Bool
}

func (s *readinessStore) Txn(ctx context.Context, fn func(storeapi.Txn) error) error {
	if s.fail.Load() {
		return errors.New("store unavailable")
	}
	return s.Store.Txn(ctx, fn)
}

func TestMergedSQLiteReopensStoredCredential(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"default", "explicit"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "control.db")
			keyPath := ""
			if mode == "explicit" {
				keyPath = filepath.Join(dir, "provided.key")
				if err := os.WriteFile(keyPath, bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			first := openTestCredentialStore(t, dbPath)
			keys, err := loadMergedWrappingKeyProvider(t.Context(), dbPath, keyPath, first)
			if err != nil {
				t.Fatal(err)
			}
			material := []byte("Bearer fake-upstream-material")
			saved := putTestCredential(t, credentials.NewStore(first, keys), material)
			if err := first.Close(t.Context()); err != nil {
				t.Fatal(err)
			}

			second := openTestCredentialStore(t, dbPath)
			keys, err = loadMergedWrappingKeyProvider(t.Context(), dbPath, keyPath, second)
			if err != nil {
				t.Fatal(err)
			}
			opened, err := credentials.NewStore(second, keys).OpenVersion(t.Context(), saved)
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Destroy()
			if !bytes.Equal(opened.Material(), material) {
				t.Fatal("reopened credential material changed")
			}
			if keyPath == "" {
				keyPath = dbPath + ".wrapping-key"
			}
			info, err := os.Stat(keyPath)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("wrapping key permissions = %o, want 600", info.Mode().Perm())
			}
			if err := os.Remove(keyPath); err != nil {
				t.Fatal(err)
			}
			if _, err := loadMergedWrappingKeyProvider(t.Context(), dbPath, "", second); !errors.Is(err, credentials.ErrKeyUnavailable) {
				t.Fatalf("error with stored credential but missing key = %v", err)
			}
			if _, err := os.Stat(dbPath + ".wrapping-key"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a replacement key file was created: %v", err)
			}
			if err := os.WriteFile(keyPath, bytes.Repeat([]byte{9}, 32), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadMergedWrappingKeyProvider(t.Context(), dbPath, keyPath, second); !errors.Is(err, credentials.ErrKeyUnavailable) {
				t.Fatalf("error with the wrong key = %v", err)
			}
		})
	}
}

func TestMergedInMemoryCredentialStore(t *testing.T) {
	t.Parallel()
	st := openTestCredentialStore(t, ":memory:")
	keys, err := loadMergedWrappingKeyProvider(t.Context(), ":memory:", "", st)
	if err != nil {
		t.Fatal(err)
	}
	putTestCredential(t, credentials.NewStore(st, keys), []byte("fake-dev-material"))
}

func openTestCredentialStore(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	st, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	return st
}

func putTestCredential(t *testing.T, st *credentials.Store, material []byte) string {
	t.Helper()
	version, err := st.PutCredential(t.Context(), "test", "upstream", "", adminv1.CredentialWrite{
		Material: material,
	})
	if err != nil {
		t.Fatal(err)
	}
	return credentials.VersionID("test", "upstream", version.Versions[0].Version)
}
