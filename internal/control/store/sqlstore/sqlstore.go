// Package sqlstore provides the shared transactional implementation used by
// the PostgreSQL and MySQL control-plane Store drivers.
package sqlstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"sync"
	"time"

	storev1 "github.com/inferbraid/inferbraid/sdk/go/store"
)

const (
	defaultPollInterval = 100 * time.Millisecond
	notificationBatch   = 128
	notificationBuffer  = 64
)

// Dialect describes the small set of SQL differences required by a driver.
type Dialect struct {
	Name                  string
	Placeholder           func(int) string
	IsConflict            func(error) bool
	AcquireMigrationLock  func(context.Context, *sql.Conn) error
	ReleaseMigrationLock  func(context.Context, *sql.Conn) error
	EnsureMigrationsTable string
	TransactionalDDL      bool
}

// Options configures a shared SQL store.
type Options struct {
	PollInterval time.Duration
}

// Store implements the control-plane Store SPI over database/sql.
type Store struct {
	db           *sql.DB
	dialect      Dialect
	pollInterval time.Duration
}

// Open verifies connectivity, applies migrations, and returns a Store.
func Open(
	ctx context.Context,
	db *sql.DB,
	dialect Dialect,
	migrationFS fs.FS,
	options Options,
) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("%s: nil database", dialect.Name)
	}
	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("%s: ping: %w", dialect.Name, err)
	}
	if err := migrate(ctx, db, dialect, migrationFS); err != nil {
		return nil, fmt.Errorf("%s: migrate: %w", dialect.Name, err)
	}
	pollInterval := options.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	return &Store{db: db, dialect: dialect, pollInterval: pollInterval}, nil
}

// Name implements store.Store.
func (s *Store) Name() string {
	return s.dialect.Name
}

// Close implements store.Store.
func (s *Store) Close(context.Context) error {
	return s.db.Close()
}

// Snapshot implements store.Store.
func (s *Store) Snapshot(ctx context.Context, key storev1.Key) (storev1.Object, error) {
	// Placeholders are generated only by the fixed driver dialect.
	//nolint:gosec // SQL values remain parameterized.
	query := fmt.Sprintf(`
SELECT revision, payload FROM objects
WHERE namespace=%s AND kind=%s AND name=%s`,
		s.placeholder(1), s.placeholder(2), s.placeholder(3))
	row := s.db.QueryRowContext(ctx, query, key.Namespace, key.Kind, key.Name)
	return scanObject(row, key)
}

// List implements storev1.Lister for Admin snapshot export.
func (s *Store) List(ctx context.Context, filter storev1.ListFilter) ([]storev1.Object, error) {
	return s.listObjects(ctx, s.db, filter)
}

func (s *Store) listObjects(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, filter storev1.ListFilter) ([]storev1.Object, error) {
	//nolint:gosec // SQL values remain parameterized.
	query := fmt.Sprintf(`
SELECT namespace, kind, name, revision, payload FROM objects
WHERE (%s = '' OR namespace = %s) AND (%s = '' OR kind = %s)
ORDER BY namespace, kind, name`,
		s.placeholder(1), s.placeholder(2), s.placeholder(3), s.placeholder(4))
	rows, err := db.QueryContext(
		ctx, query,
		filter.Namespace, filter.Namespace,
		filter.Kind, filter.Kind,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]storev1.Object, 0)
	for rows.Next() {
		var obj storev1.Object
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

// Txn implements store.Store. Row locks and conditional writes keep related
// release, member, revocation, and generation records in one atomic boundary.
func (s *Store) Txn(ctx context.Context, fn func(storev1.Txn) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("%s: begin transaction: %w", s.Name(), err)
	}
	handle := &txn{store: s, tx: tx}
	if err := fn(handle); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s: commit transaction: %w", s.Name(), err)
	}
	return nil
}

// Subscribe implements store.Notifier. Events are wake-up hints backed by a
// bounded stream; consumers must always reread authoritative state and
// periodically reconcile.
func (s *Store) Subscribe(
	ctx context.Context,
	after storev1.Cursor,
	filter storev1.NotifyFilter,
) (storev1.Subscription, error) {
	cursor := int64(0)
	if after != "" {
		parsed, err := strconv.ParseInt(string(after), 10, 64)
		if err != nil || parsed < 0 {
			return nil, fmt.Errorf("%s: invalid notification cursor %q", s.Name(), after)
		}
		cursor = parsed
	}
	subCtx, cancel := context.WithCancel(ctx)
	subscription := &subscription{
		cancel: cancel,
		events: make(chan storev1.Notification, notificationBuffer),
		done:   make(chan struct{}),
	}
	go func() {
		defer cancel()
		s.pollNotifications(subCtx, subscription, cursor, filter)
	}()
	return subscription, nil
}

func (s *Store) pollNotifications(
	ctx context.Context,
	subscription *subscription,
	cursor int64,
	filter storev1.NotifyFilter,
) {
	defer close(subscription.done)
	defer close(subscription.events)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		events, err := s.readNotifications(ctx, cursor, filter)
		if err != nil {
			return
		}
		for _, event := range events {
			parsed, _ := strconv.ParseInt(string(event.Cursor), 10, 64)
			cursor = parsed
			select {
			case subscription.events <- event:
			case <-ctx.Done():
				return
			default:
				// Closing on backpressure makes loss explicit. A caller then
				// resubscribes and reconciles from authoritative state.
				return
			}
		}
		if len(events) == notificationBatch {
			timer.Reset(0)
		} else {
			timer.Reset(s.pollInterval)
		}
	}
}

func (s *Store) readNotifications(
	ctx context.Context,
	cursor int64,
	filter storev1.NotifyFilter,
) ([]storev1.Notification, error) {
	args := []any{cursor}
	var query strings.Builder
	fmt.Fprintf(&query, `
SELECT sequence_id, namespace, kind, name, event_type
FROM change_log WHERE sequence_id > %s`, s.placeholder(len(args)))
	if filter.Namespace != "" {
		args = append(args, filter.Namespace)
		fmt.Fprintf(&query, " AND namespace = %s", s.placeholder(len(args)))
	}
	if len(filter.Kinds) > 0 {
		query.WriteString(" AND kind IN (")
		for i, kind := range filter.Kinds {
			if i > 0 {
				query.WriteByte(',')
			}
			args = append(args, kind)
			query.WriteString(s.placeholder(len(args)))
		}
		query.WriteByte(')')
	}
	query.WriteString(" ORDER BY sequence_id LIMIT 128")
	rows, err := s.db.QueryContext(ctx, query.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]storev1.Notification, 0, notificationBatch)
	for rows.Next() {
		var sequence int64
		var event storev1.Notification
		if err := rows.Scan(
			&sequence,
			&event.Key.Namespace,
			&event.Key.Kind,
			&event.Key.Name,
			&event.Type,
		); err != nil {
			return nil, err
		}
		event.Cursor = storev1.Cursor(strconv.FormatInt(sequence, 10))
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *Store) placeholder(index int) string {
	return s.dialect.Placeholder(index)
}

type txn struct {
	store *Store
	tx    *sql.Tx
}

func (t *txn) List(ctx context.Context, filter storev1.ListFilter) ([]storev1.Object, error) {
	return t.store.listObjects(ctx, t.tx, filter)
}

func (t *txn) Get(ctx context.Context, key storev1.Key) (storev1.Object, error) {
	// Placeholders are generated only by the fixed driver dialect.
	//nolint:gosec // SQL values remain parameterized.
	query := fmt.Sprintf(`
SELECT revision, payload FROM objects
WHERE namespace=%s AND kind=%s AND name=%s
FOR UPDATE`, t.store.placeholder(1), t.store.placeholder(2), t.store.placeholder(3))
	row := t.tx.QueryRowContext(ctx, query, key.Namespace, key.Kind, key.Name)
	return scanObject(row, key)
}

func (t *txn) Put(ctx context.Context, obj storev1.Object, expectedRevision string) error {
	return t.put(ctx, obj, expectedRevision, storev1.NotificationPut)
}

func (t *txn) put(
	ctx context.Context,
	obj storev1.Object,
	expectedRevision string,
	eventType storev1.NotificationType,
) error {
	if obj.Revision == "" {
		obj.Revision = strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	now := time.Now().UTC()
	if expectedRevision == "" {
		// Placeholders are generated only by the fixed driver dialect.
		//nolint:gosec // SQL values remain parameterized.
		query := fmt.Sprintf(`
INSERT INTO objects(namespace, kind, name, revision, payload, updated_at)
VALUES(%s,%s,%s,%s,%s,%s)`,
			t.store.placeholder(1), t.store.placeholder(2), t.store.placeholder(3),
			t.store.placeholder(4), t.store.placeholder(5), t.store.placeholder(6))
		if _, err := t.tx.ExecContext(
			ctx,
			query,
			obj.Key.Namespace,
			obj.Key.Kind,
			obj.Key.Name,
			obj.Revision,
			obj.Payload,
			now,
		); err != nil {
			if t.store.dialect.IsConflict != nil && t.store.dialect.IsConflict(err) {
				return storev1.ErrConflict
			}
			return err
		}
	} else {
		// Placeholders are generated only by the fixed driver dialect.
		//nolint:gosec // SQL values remain parameterized.
		query := fmt.Sprintf(`
UPDATE objects SET revision=%s, payload=%s, updated_at=%s
WHERE namespace=%s AND kind=%s AND name=%s AND revision=%s`,
			t.store.placeholder(1), t.store.placeholder(2), t.store.placeholder(3),
			t.store.placeholder(4), t.store.placeholder(5), t.store.placeholder(6),
			t.store.placeholder(7))
		result, err := t.tx.ExecContext(
			ctx,
			query,
			obj.Revision,
			obj.Payload,
			now,
			obj.Key.Namespace,
			obj.Key.Kind,
			obj.Key.Name,
			expectedRevision,
		)
		if err != nil {
			return err
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected != 1 {
			return storev1.ErrConflict
		}
	}
	return t.recordChange(ctx, obj.Key, eventType)
}

func (t *txn) Delete(ctx context.Context, key storev1.Key, expectedRevision string) error {
	current, err := t.Get(ctx, key)
	if err != nil {
		return err
	}
	if current.Revision != expectedRevision {
		return storev1.ErrConflict
	}
	// Placeholders are generated only by the fixed driver dialect.
	//nolint:gosec // SQL values remain parameterized.
	query := fmt.Sprintf(`
DELETE FROM objects WHERE namespace=%s AND kind=%s AND name=%s AND revision=%s`,
		t.store.placeholder(1), t.store.placeholder(2), t.store.placeholder(3),
		t.store.placeholder(4))
	result, err := t.tx.ExecContext(
		ctx,
		query,
		key.Namespace,
		key.Kind,
		key.Name,
		expectedRevision,
	)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return storev1.ErrConflict
	}
	return t.recordChange(ctx, key, storev1.NotificationDelete)
}

func (t *txn) CommitReleaseAtomic(
	ctx context.Context,
	req storev1.CommitReleaseRequest,
) (storev1.CommitReleaseResult, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return storev1.CommitReleaseResult{}, err
	}
	key := storev1.Key{
		Namespace: "_system",
		Kind:      "release_group",
		Name:      req.ReleaseGroup,
	}
	current, err := t.Get(ctx, key)
	expected := ""
	switch {
	case err == nil:
		expected = current.Revision
		var previous storev1.CommitReleaseRequest
		if json.Unmarshal(current.Payload, &previous) == nil &&
			previous.CandidateRev != "" &&
			req.BaseRevision != "" &&
			previous.CandidateRev != req.BaseRevision {
			return storev1.CommitReleaseResult{}, storev1.ErrConflict
		}
	case errors.Is(err, storev1.ErrNotFound):
	default:
		return storev1.CommitReleaseResult{}, err
	}
	if err := t.put(ctx, storev1.Object{
		Key:      key,
		Revision: req.CandidateRev,
		Payload:  payload,
	}, expected, storev1.NotificationRelease); err != nil {
		return storev1.CommitReleaseResult{}, err
	}
	return storev1.CommitReleaseResult{
		DesiredRevision: req.CandidateRev,
		Committed:       true,
	}, nil
}

func (t *txn) recordChange(
	ctx context.Context,
	key storev1.Key,
	eventType storev1.NotificationType,
) error {
	// Placeholders are generated only by the fixed driver dialect.
	//nolint:gosec // SQL values remain parameterized.
	query := fmt.Sprintf(`
INSERT INTO change_log(namespace, kind, name, event_type, created_at)
VALUES(%s,%s,%s,%s,%s)`,
		t.store.placeholder(1), t.store.placeholder(2), t.store.placeholder(3),
		t.store.placeholder(4), t.store.placeholder(5))
	_, err := t.tx.ExecContext(
		ctx,
		query,
		key.Namespace,
		key.Kind,
		key.Name,
		eventType,
		time.Now().UTC(),
	)
	return err
}

type rowScanner interface {
	Scan(...any) error
}

func scanObject(row rowScanner, key storev1.Key) (storev1.Object, error) {
	object := storev1.Object{Key: key}
	if err := row.Scan(&object.Revision, &object.Payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return storev1.Object{}, storev1.ErrNotFound
		}
		return storev1.Object{}, err
	}
	return object, nil
}

type subscription struct {
	cancel    context.CancelFunc
	events    chan storev1.Notification
	done      chan struct{}
	closeOnce sync.Once
}

func (s *subscription) Events() <-chan storev1.Notification {
	return s.events
}

func (s *subscription) Close() error {
	s.closeOnce.Do(s.cancel)
	<-s.done
	return nil
}

type migration struct {
	version  int64
	phase    string
	checksum string
	body     string
}

func migrate(ctx context.Context, db *sql.DB, dialect Dialect, migrationFS fs.FS) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := dialect.AcquireMigrationLock(ctx, conn); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = dialect.ReleaseMigrationLock(releaseCtx, conn)
	}()
	if _, err := conn.ExecContext(ctx, dialect.EnsureMigrationsTable); err != nil {
		return fmt.Errorf("ensure migration table: %w", err)
	}
	migrations, err := loadMigrations(migrationFS)
	if err != nil {
		return err
	}
	for _, next := range migrations {
		var phase, checksum string
		// Placeholders are generated only by the fixed driver dialect.
		//nolint:gosec // SQL values remain parameterized.
		query := fmt.Sprintf(
			"SELECT phase, checksum FROM store_schema_migrations WHERE version=%s",
			dialect.Placeholder(1),
		)
		err := conn.QueryRowContext(ctx, query, next.version).Scan(&phase, &checksum)
		switch {
		case err == nil:
			if phase != next.phase || checksum != next.checksum {
				return fmt.Errorf("migration %d metadata mismatch", next.version)
			}
			continue
		case errors.Is(err, sql.ErrNoRows):
		default:
			return err
		}
		if err := applyMigration(ctx, conn, dialect, next); err != nil {
			return fmt.Errorf("migration %03d_%s: %w", next.version, next.phase, err)
		}
	}
	return nil
}

func applyMigration(
	ctx context.Context,
	conn *sql.Conn,
	dialect Dialect,
	next migration,
) error {
	statements := splitStatements(next.body)
	if dialect.TransactionalDDL {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, statement := range statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
		if err := insertMigration(ctx, tx, dialect, next); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}
	// MySQL DDL commits implicitly. Every migration statement is idempotent;
	// recording the version last makes an interrupted migration recoverable.
	for _, statement := range statements {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return insertMigration(ctx, conn, dialect, next)
}

type sqlExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertMigration(
	ctx context.Context,
	execer sqlExecer,
	dialect Dialect,
	next migration,
) error {
	query := fmt.Sprintf(`
INSERT INTO store_schema_migrations(version, phase, checksum, applied_at)
VALUES(%s,%s,%s,%s)`,
		dialect.Placeholder(1),
		dialect.Placeholder(2),
		dialect.Placeholder(3),
		dialect.Placeholder(4),
	)
	_, err := execer.ExecContext(
		ctx,
		query,
		next.version,
		next.phase,
		next.checksum,
		time.Now().UTC(),
	)
	return err
}

func loadMigrations(migrationFS fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	result := make([]migration, 0, len(entries))
	var previous int64
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".sql")
		parts := strings.SplitN(name, "_", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid migration filename %q", entry.Name())
		}
		version, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || version != previous+1 {
			return nil, fmt.Errorf("non-contiguous migration version in %q", entry.Name())
		}
		body, err := fs.ReadFile(migrationFS, "migrations/"+entry.Name())
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(body)
		result = append(result, migration{
			version:  version,
			phase:    parts[1],
			checksum: hex.EncodeToString(sum[:]),
			body:     string(body),
		})
		previous = version
	}
	if len(result) == 0 {
		return nil, errors.New("no SQL migrations found")
	}
	return result, nil
}

func splitStatements(body string) []string {
	parts := strings.Split(body, ";")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		statement := strings.TrimSpace(part)
		if statement != "" {
			result = append(result, statement)
		}
	}
	return result
}

var (
	_ storev1.Store    = (*Store)(nil)
	_ storev1.Notifier = (*Store)(nil)
)
