package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/credentials"
	storeapi "github.com/inferbraid/inferbraid/sdk/go/store"
)

const localAdminToken = "test-token"

func mergedAdminAuthorization(server *admin.Server, handler http.Handler, token string) http.Handler {
	if token == "" || token == localAdminToken {
		return handler
	}
	server.Tokens[token] = server.Tokens[localAdminToken]
	delete(server.Tokens, localAdminToken)

	// Some app-level and informational routes do not go through the Admin
	// permission check. Protect them when the operator configures a token.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/admin/") && !authorizeAppAdmin(w, r, token) {
			return
		}
		handler.ServeHTTP(w, r)
	})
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
