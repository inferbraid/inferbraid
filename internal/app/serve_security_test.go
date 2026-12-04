package app

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
)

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
			handler := mergedAdminAuthorization(server, server.Handler(), tt.configured)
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
