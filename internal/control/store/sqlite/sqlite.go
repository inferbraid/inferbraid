// Package sqlite implements the control-plane Store SPI with SQLite.
package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // SQLite driver registration

	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Store is a SQLite-backed control-plane store suitable for single-node deployments.
type Store struct {
	db *sql.DB
	mu sync.Mutex // serializes writers for correct CAS under SQLite
}

// DeclarationVersion is one immutable declaration input selected by a release.
type DeclarationVersion struct {
	Namespace string
	Kind      string
	Name      string
	Revision  string
	Payload   []byte
}

// ImmutablePlan is the exact compiled plan covered by Digest.
type ImmutablePlan struct {
	ReleaseGroup string
	Revision     string
	Digest       string
	Payload      []byte
}

// Open opens or creates a SQLite database at path (file path, not DSN URL).
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("sqlite: empty path")
	}
	location := url.URL{Scheme: "file", Opaque: ":memory:"}
	if path != ":memory:" {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("sqlite: resolve path: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(absolute), 0o755); err != nil {
			return nil, fmt.Errorf("sqlite: mkdir: %w", err)
		}
		location.Opaque = ""
		location.Path = filepath.ToSlash(absolute)
	}
	// Acquire the write reservation before a transaction reads its CAS base.
	// With deferred transactions SQLite can reject a read-to-write upgrade
	// immediately, even when a busy timeout is set.
	location.RawQuery = url.Values{
		"_txlock": {"immediate"},
		"_pragma": {"busy_timeout(1000)"},
	}.Encode()
	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return nil, fmt.Errorf("sqlite: open: %w", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	const ddl = `
CREATE TABLE IF NOT EXISTS objects (
  namespace TEXT NOT NULL,
  kind TEXT NOT NULL,
  name TEXT NOT NULL,
  revision TEXT NOT NULL,
  payload BLOB NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY(namespace, kind, name)
);`
	_, err := s.db.ExecContext(context.Background(), ddl)
	return err
}

// Name implements store.Store.
func (s *Store) Name() string { return "sqlite" }

// Close implements store.Store.
func (s *Store) Close(context.Context) error {
	return s.db.Close()
}

// Snapshot implements store.Store.
func (s *Store) Snapshot(ctx context.Context, key store.Key) (store.Object, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT revision, payload FROM objects
WHERE namespace=? AND kind=? AND name=?`, key.Namespace, key.Kind, key.Name)
	var obj store.Object
	obj.Key = key
	if err := row.Scan(&obj.Revision, &obj.Payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.Object{}, store.ErrNotFound
		}
		return store.Object{}, err
	}
	return obj, nil
}

// List implements store.Lister for Admin snapshot export.
func (s *Store) List(ctx context.Context, filter store.ListFilter) ([]store.Object, error) {
	return listObjects(ctx, s.db, filter)
}

func listObjects(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, filter store.ListFilter) ([]store.Object, error) {
	query := `
SELECT namespace, kind, name, revision, payload FROM objects
WHERE (? = '' OR namespace = ?) AND (? = '' OR kind = ?)
ORDER BY namespace, kind, name`
	rows, err := db.QueryContext(
		ctx, query,
		filter.Namespace, filter.Namespace,
		filter.Kind, filter.Kind,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]store.Object, 0)
	for rows.Next() {
		var obj store.Object
		if err := rows.Scan(
			&obj.Key.Namespace, &obj.Key.Kind, &obj.Key.Name,
			&obj.Revision, &obj.Payload,
		); err != nil {
			return nil, err
		}
		out = append(out, obj)
	}
	return out, rows.Err()
}

// Txn implements store.Store.
func (s *Store) Txn(ctx context.Context, fn func(store.Txn) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	t := &txn{tx: tx}
	if err := fn(t); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// PutDeclarationVersion stores an immutable declaration version. Repeating
// the same content is idempotent; changing content under the same identity
// returns store.ErrConflict.
func (s *Store) PutDeclarationVersion(ctx context.Context, v DeclarationVersion) error {
	if v.Namespace == "" || v.Kind == "" || v.Name == "" || v.Revision == "" {
		return fmt.Errorf("sqlite: declaration identity is incomplete")
	}
	key := declarationKey(v.Namespace, v.Kind, v.Name, v.Revision)
	return s.putImmutable(ctx, key, v.Payload)
}

// DeclarationVersion loads an immutable declaration version.
func (s *Store) DeclarationVersion(ctx context.Context, namespace, kind, name, revision string) (DeclarationVersion, error) {
	obj, err := s.Snapshot(ctx, declarationKey(namespace, kind, name, revision))
	if err != nil {
		return DeclarationVersion{}, err
	}
	return DeclarationVersion{
		Namespace: namespace,
		Kind:      kind,
		Name:      name,
		Revision:  revision,
		Payload:   append([]byte(nil), obj.Payload...),
	}, nil
}

// PutImmutablePlan stores the exact bytes for a compiled plan.
func (s *Store) PutImmutablePlan(ctx context.Context, p ImmutablePlan) error {
	if p.ReleaseGroup == "" || p.Revision == "" || p.Digest == "" {
		return fmt.Errorf("sqlite: plan identity is incomplete")
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("sqlite: encode immutable plan: %w", err)
	}
	return s.putImmutable(ctx, planKey(p.ReleaseGroup, p.Revision), payload)
}

// ImmutablePlan loads a compiled plan by release group and revision.
func (s *Store) ImmutablePlan(ctx context.Context, releaseGroup, revision string) (ImmutablePlan, error) {
	obj, err := s.Snapshot(ctx, planKey(releaseGroup, revision))
	if err != nil {
		return ImmutablePlan{}, err
	}
	var p ImmutablePlan
	if err := json.Unmarshal(obj.Payload, &p); err != nil {
		return ImmutablePlan{}, fmt.Errorf("sqlite: decode immutable plan: %w", err)
	}
	return p, nil
}

func (s *Store) putImmutable(ctx context.Context, key store.Key, payload []byte) error {
	return s.Txn(ctx, func(tx store.Txn) error {
		current, err := tx.Get(ctx, key)
		switch {
		case err == nil:
			if bytes.Equal(current.Payload, payload) {
				return nil
			}
			return store.ErrConflict
		case errors.Is(err, store.ErrNotFound):
			return tx.Put(ctx, store.Object{
				Key:      key,
				Revision: "1",
				Payload:  append([]byte(nil), payload...),
			}, "")
		default:
			return err
		}
	})
}

func declarationKey(namespace, kind, name, revision string) store.Key {
	return store.Key{
		Namespace: namespace,
		Kind:      "declaration_version",
		Name:      encodeKey(kind, name, revision),
	}
}

func planKey(releaseGroup, revision string) store.Key {
	return store.Key{
		Namespace: "_system",
		Kind:      "immutable_plan",
		Name:      encodeKey(releaseGroup, revision),
	}
}

func encodeKey(parts ...string) string {
	var b strings.Builder
	for i, part := range parts {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(base64.RawURLEncoding.EncodeToString([]byte(part)))
	}
	return b.String()
}

type txn struct {
	tx *sql.Tx
}

func (t *txn) List(ctx context.Context, filter store.ListFilter) ([]store.Object, error) {
	return listObjects(ctx, t.tx, filter)
}

func (t *txn) Get(ctx context.Context, key store.Key) (store.Object, error) {
	row := t.tx.QueryRowContext(ctx, `
SELECT revision, payload FROM objects
WHERE namespace=? AND kind=? AND name=?`, key.Namespace, key.Kind, key.Name)
	var obj store.Object
	obj.Key = key
	if err := row.Scan(&obj.Revision, &obj.Payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return store.Object{}, store.ErrNotFound
		}
		return store.Object{}, err
	}
	return obj, nil
}

func (t *txn) Put(ctx context.Context, obj store.Object, expectedRevision string) error {
	cur, err := t.Get(ctx, obj.Key)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if errors.Is(err, store.ErrNotFound) {
		if expectedRevision != "" {
			return store.ErrConflict
		}
	} else if cur.Revision != expectedRevision {
		return store.ErrConflict
	}
	if obj.Revision == "" {
		obj.Revision = fmt.Sprintf("%d", time.Now().UnixNano())
	}
	_, err = t.tx.ExecContext(ctx, `
INSERT INTO objects(namespace, kind, name, revision, payload, updated_at)
VALUES(?,?,?,?,?,?)
ON CONFLICT(namespace, kind, name) DO UPDATE SET
  revision=excluded.revision,
  payload=excluded.payload,
  updated_at=excluded.updated_at
`, obj.Key.Namespace, obj.Key.Kind, obj.Key.Name, obj.Revision, obj.Payload, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (t *txn) Delete(ctx context.Context, key store.Key, expectedRevision string) error {
	cur, err := t.Get(ctx, key)
	if err != nil {
		return err
	}
	if cur.Revision != expectedRevision {
		return store.ErrConflict
	}
	_, err = t.tx.ExecContext(ctx, `
DELETE FROM objects WHERE namespace=? AND kind=? AND name=?`, key.Namespace, key.Kind, key.Name)
	return err
}

func (t *txn) CommitReleaseAtomic(ctx context.Context, req store.CommitReleaseRequest) (store.CommitReleaseResult, error) {
	// Minimal durable marker for foundation; full gate validation lands with the release coordinator.
	payload, err := json.Marshal(req)
	if err != nil {
		return store.CommitReleaseResult{}, err
	}
	key := store.Key{Namespace: "_system", Kind: "release_group", Name: req.ReleaseGroup}
	cur, err := t.Get(ctx, key)
	expected := ""
	if err == nil {
		expected = cur.Revision
		var prev store.CommitReleaseRequest
		if uerr := json.Unmarshal(cur.Payload, &prev); uerr == nil {
			if prev.CandidateRev != "" && req.BaseRevision != "" && prev.CandidateRev != req.BaseRevision {
				return store.CommitReleaseResult{}, store.ErrConflict
			}
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.CommitReleaseResult{}, err
	}
	obj := store.Object{Key: key, Revision: req.CandidateRev, Payload: payload}
	if err := t.Put(ctx, obj, expected); err != nil {
		return store.CommitReleaseResult{}, err
	}
	return store.CommitReleaseResult{DesiredRevision: req.CandidateRev, Committed: true}, nil
}

// ParsePath converts sqlite:///path or plain path into a filesystem path.
func ParsePath(dsn string) (string, error) {
	const prefix = "sqlite://"
	switch {
	case strings.HasPrefix(dsn, prefix):
		p := strings.TrimPrefix(dsn, prefix)
		if p == "" {
			return "", fmt.Errorf("sqlite: empty path in dsn")
		}
		return p, nil
	case dsn == "":
		return "", fmt.Errorf("sqlite: empty dsn")
	default:
		return dsn, nil
	}
}
