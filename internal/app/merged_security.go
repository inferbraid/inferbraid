package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	storeapi "github.com/inferbraid/inferbraid/sdk/go/store"
)

const localAdminToken = "test-token"

// DefaultAdminListen returns the default Admin address for a process role.
func DefaultAdminListen(mode string) string {
	if mode == "cp" {
		return ":9090" // Split CP requires mTLS on this listener.
	}
	return "127.0.0.1:9090"
}

func configureAdminSecurity(opt *ServeOptions) error {
	if opt.AdminListen == "" {
		opt.AdminListen = DefaultAdminListen(opt.Mode)
	}
	merged := opt.Mode == "" || opt.Mode == "merged"
	if opt.AllowInsecureAdmin && (opt.Production || !merged) {
		return errors.New("--allow-insecure-admin is only supported in merged development mode and cannot be combined with --production")
	}
	if opt.AdminTokenFile != "" {
		token, err := ReadAdminTokenFile(opt.AdminTokenFile)
		if err != nil {
			return err
		}
		opt.AdminToken = token
	}
	if opt.AdminToken == "" && !opt.Production {
		opt.AdminToken = localAdminToken
	}
	if opt.Mode != "dp" || strings.TrimSpace(opt.MetricsAddr) != "" {
		if err := ValidateAdminToken(opt.AdminToken, opt.Production); err != nil {
			return err
		}
	}
	if merged {
		host, _, err := net.SplitHostPort(opt.AdminListen)
		if err != nil {
			return fmt.Errorf("invalid --admin-listen: %w", err)
		}
		address, err := netip.ParseAddr(host)
		loopback := err == nil && address.Unmap().IsLoopback()
		productionConfig := opt.Production && opt.AdminTokenFile != ""
		if !loopback && !opt.AllowInsecureAdmin && !productionConfig {
			return errors.New("non-loopback merged --admin-listen requires --production with --admin-token-file, or --allow-insecure-admin for development")
		}
	}
	return nil
}

// ReadAdminTokenFile reads a bearer token from a file. The token never appears
// in process arguments or startup logs; only the path is passed on the CLI.
func ReadAdminTokenFile(path string) (string, error) {
	return readBearerTokenFile(path, "admin")
}

func readBearerTokenFile(path, role string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", fmt.Errorf("%s token file path is required", role)
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s token file: %w", role, err)
	}
	token := strings.TrimSpace(string(payload))
	clear(payload)
	if token == "" {
		return "", fmt.Errorf("%s token file is empty", role)
	}
	if len(token) > 4096 {
		return "", fmt.Errorf("%s token file is too large", role)
	}
	return token, nil
}

// ValidateAdminToken rejects empty and development tokens in production mode.
func ValidateAdminToken(token string, strict bool) error {
	if strings.TrimSpace(token) == "" {
		return errors.New("admin token is required")
	}
	if strings.ContainsAny(token, " \t\r\n") {
		return errors.New("admin token must contain one bearer token")
	}
	if strict && strings.TrimSpace(token) == localAdminToken {
		return errors.New("production mode rejects the development admin token; use --admin-token-file")
	}
	return nil
}

func loadOperatorTokenFile(path, adminToken string) (string, error) {
	token, err := readBearerTokenFile(path, "operator")
	if err != nil {
		return "", err
	}
	if token == localAdminToken {
		return "", errors.New("operator token cannot be the development admin token")
	}
	if token == strings.TrimSpace(adminToken) {
		return "", errors.New("operator token must be distinct from the admin token")
	}
	if strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("operator token file must contain one bearer token")
	}
	return token, nil
}

func mergedAdminAuthorization(server *admin.Server, handler http.Handler, token string, strict bool) http.Handler {
	if strict && token == localAdminToken {
		token = ""
	}
	if server != nil && (strict || (token != "" && token != localAdminToken)) {
		if server.Tokens == nil {
			server.Tokens = make(map[string]admin.TokenGrant)
		}
		if token != "" {
			server.Tokens[token] = server.Tokens[localAdminToken]
		}
		delete(server.Tokens, localAdminToken)
	}

	// Some app-level and informational routes do not go through the Admin
	// permission check. Protect all of them under /admin/; unauthenticated
	// probes expose only minimal liveness/readiness state in strict mode.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strict && r.Method == http.MethodGet &&
			(r.URL.Path == "/healthz" || r.URL.Path == "/readyz") {
			status := "ok"
			if r.URL.Path == "/readyz" {
				if server == nil || !adminStoreReady(r.Context(), server.Store) {
					writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
					return
				}
				status = "ready"
			}
			writeAppJSON(w, http.StatusOK, map[string]string{"status": status})
			return
		}
		path := pathpkg.Clean("/" + r.URL.Path)
		if path == "/admin" || strings.HasPrefix(path, "/admin/") || (strict && path == "/statusz") {
			w.Header().Set("Cache-Control", "no-store")
			grant := crdSourceGrant(server, bearerFromRequest(r))
			if grant.Subject != "" {
				_, pattern := server.Mux.Handler(r)
				if len(r.Header.Values("Authorization")) != 1 || (r.URL.Path == "/admin/v1/status" && !grant.Allows(adminv1.PermissionStatusRead, "", "")) || (pattern == "" && bearerFromRequest(r) != token) {
					writeAppJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
					return
				}
			}
			if grant.AllowCRDSource {
				if !operatorAdminRoute(server, r, grant) || !server.CurrentOperator(r.Context(), grant) {
					writeAppJSON(w, http.StatusForbidden, &adminv1.APIError{
						Code: adminv1.ErrorForbidden, Status: http.StatusForbidden,
						Message: "Operator credential is not authorized for this operation",
					})
					return
				}
				if r.URL.Path == "/admin/v1/status" {
					server.ServeWriterStatus(w, r)
					return
				}
			} else if grant.Subject == "" && (strict || (token != "" && token != localAdminToken)) && !authorizeAppAdmin(w, r, token) {
				return
			}
		}
		handler.ServeHTTP(w, r)
	})
}

func crdSourceGrant(server *admin.Server, token string) admin.TokenGrant {
	if server != nil && token != "" {
		return server.Tokens[token]
	}
	return admin.TokenGrant{}
}

func operatorAdminRoute(server *admin.Server, r *http.Request, grant admin.TokenGrant) bool {
	// Match the registered route, not a decoded URL prefix. Only the two
	// status handlers bypass the Admin server's per-operation permissions.
	_, pattern := server.Mux.Handler(r)
	_, path, _ := strings.Cut(pattern, " ")
	switch path {
	case "/admin/v1/status", "/admin/v1/release-groups/{group}/status":
		return r.Method == http.MethodGet && grant.Permissions[adminv1.PermissionStatusRead]
	case "/admin/v1/release-requests", "/admin/v1/release-inventory", "/admin/v1/releases", "/admin/v1/releases/{id}":
		return true
	default:
		return strings.HasPrefix(path, "/admin/v1/namespaces/{ns}/")
	}
}

func loadMergedWrappingKeyProvider(
	ctx context.Context,
	dbPath, keyPath string,
	store storeapi.Lister,
) (credentials.KeyProvider, error) {
	if keyPath != "" {
		keys, err := loadWrappingKeyProvider(keyPath)
		if err != nil {
			return nil, err
		}
		return keys, validateMergedWrappingKeys(ctx, store, keys)
	}

	filename, query, _ := strings.Cut(dbPath, "?")
	if filename == ":memory:" || filename == "file::memory:" {
		return credentials.NewEphemeralKeyProvider()
	}
	if strings.HasPrefix(filename, "file:") {
		if options, err := url.ParseQuery(query); err == nil && options.Get("mode") == "memory" {
			return credentials.NewEphemeralKeyProvider()
		}
		return nil, errors.New("merged mode requires --wrapping-key-file for a file-backed SQLite URI")
	}

	filename, err := filepath.EvalSymlinks(filename)
	if err != nil {
		return nil, fmt.Errorf("resolve SQLite database path: %w", err)
	}
	keyPath = filename + ".wrapping-key"
	keys, err := readGeneratedWrappingKey(keyPath)
	if errors.Is(err, os.ErrNotExist) {
		if err := validateMergedWrappingKeys(ctx, store, nil); err != nil {
			return nil, err
		}
		if err := createGeneratedWrappingKey(keyPath); err != nil {
			return nil, fmt.Errorf("create SQLite wrapping key: %w", err)
		}
		keys, err = readGeneratedWrappingKey(keyPath)
	}
	if err != nil {
		return nil, fmt.Errorf("read SQLite wrapping key: %w", err)
	}
	return keys, validateMergedWrappingKeys(ctx, store, keys)
}

func validateMergedWrappingKeys(ctx context.Context, store storeapi.Lister, keys credentials.KeyProvider) error {
	if err := credentials.VerifyStoredWrappingKeys(ctx, store, keys); err != nil {
		return fmt.Errorf("cannot open stored credentials; restore the original wrapping key file or configure it with --wrapping-key-file: %w", err)
	}
	return nil
}

func readGeneratedWrappingKey(path string) (credentials.KeyProvider, error) {
	// The default SQLite directory may be shared (for example, /tmp).
	// Do not accept another user's file, a symlink, or a blocking special file.
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return nil, err
	}
	const keyBytes = 32
	if info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0o077 != 0 ||
		int(info.Uid) != os.Geteuid() || info.Size != keyBytes {
		return nil, errors.New("generated wrapping key must be a private, regular 32-byte file owned by the service user")
	}
	master := make([]byte, keyBytes)
	if _, err := io.ReadFull(file, master); err != nil {
		clear(master)
		return nil, err
	}
	return &derivedKeyProvider{master: master}, nil
}

func createGeneratedWrappingKey(path string) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".inferbraid-wrapping-key-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	defer file.Close()

	var master [32]byte
	defer clear(master[:])
	if _, err := rand.Read(master[:]); err != nil {
		return err
	}
	if _, err := file.Write(master[:]); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	// A hard link publishes the complete file without replacing a key created
	// by a concurrent starter. Sync the directory before allowing DB writes.
	if err := os.Link(file.Name(), path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
