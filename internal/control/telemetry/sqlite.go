package telemetry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // register pure-Go sqlite driver for dedicated telemetry storage
)

const sqliteDriver = "sqlite"

// SQLiteOptions configures the dedicated telemetry database file.
type SQLiteOptions struct {
	Path            string
	RetentionDays   int
	MaxLogRows      int64
	RollupRetention int
}

var _ Store = (*SQLiteStore)(nil)

// SQLiteStore persists telemetry facts outside the configuration store.
type SQLiteStore struct {
	db                  *sql.DB
	retentionDays       int
	rollupRetentionDays int
	maxLogRows          int64
	mu                  sync.Mutex
}

// OpenSQLite opens or creates the telemetry SQLite database.
func OpenSQLite(opts SQLiteOptions) (*SQLiteStore, error) {
	if strings.TrimSpace(opts.Path) == "" {
		return nil, errors.New("telemetry: empty sqlite path")
	}
	if err := os.MkdirAll(filepath.Dir(opts.Path), 0o750); err != nil {
		return nil, fmt.Errorf("telemetry: create sqlite directory: %w", err)
	}
	db, err := sql.Open("sqlite", opts.Path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, fmt.Errorf("telemetry: open sqlite: %w", err)
	}
	store := &SQLiteStore{
		db:                  db,
		retentionDays:       opts.RetentionDays,
		rollupRetentionDays: opts.RollupRetention,
		maxLogRows:          opts.MaxLogRows,
	}
	if store.retentionDays <= 0 {
		store.retentionDays = 7
	}
	if store.rollupRetentionDays <= 0 {
		store.rollupRetentionDays = 30
	}
	if store.maxLogRows <= 0 {
		store.maxLogRows = 200_000
	}
	if err := store.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *SQLiteStore) migrate() error {
	_, err := s.db.ExecContext(context.Background(), `
CREATE TABLE IF NOT EXISTS telemetry_request_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ts_unix_ms INTEGER NOT NULL,
    request_id TEXT NOT NULL,
    release_group TEXT NOT NULL DEFAULT '',
    instance_id TEXT NOT NULL DEFAULT '',
    namespace TEXT NOT NULL DEFAULT 'default',
    entry_id TEXT NOT NULL DEFAULT '',
    route_key TEXT NOT NULL DEFAULT '',
    operation_id TEXT NOT NULL DEFAULT '',
    pool_id TEXT NOT NULL DEFAULT '',
    endpoint_id TEXT NOT NULL DEFAULT '',
    subject TEXT NOT NULL DEFAULT '',
    listener TEXT NOT NULL DEFAULT '',
    status_code INTEGER NOT NULL DEFAULT 0,
    result TEXT NOT NULL DEFAULT '',
    failure_kind TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 1,
    attempt_failures TEXT NOT NULL DEFAULT '',
    stream INTEGER NOT NULL DEFAULT 0,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    ttft_ms INTEGER NOT NULL DEFAULT 0,
    usage_availability TEXT NOT NULL DEFAULT 'missing',
    usage_semantics TEXT NOT NULL DEFAULT '',
    input_tokens INTEGER,
    output_tokens INTEGER,
    total_tokens INTEGER
);
CREATE INDEX IF NOT EXISTS idx_tel_logs_ts ON telemetry_request_logs (ts_unix_ms DESC);
CREATE INDEX IF NOT EXISTS idx_tel_logs_ns_ts ON telemetry_request_logs (namespace, ts_unix_ms DESC);
CREATE INDEX IF NOT EXISTS idx_tel_logs_route_ts ON telemetry_request_logs (route_key, ts_unix_ms DESC);
CREATE INDEX IF NOT EXISTS idx_tel_logs_subject_ts ON telemetry_request_logs (subject, ts_unix_ms DESC);
CREATE INDEX IF NOT EXISTS idx_tel_logs_req_id ON telemetry_request_logs (request_id);
CREATE TABLE IF NOT EXISTS telemetry_rollup_minute (
    bucket_unix_ms BIGINT NOT NULL,
    namespace TEXT NOT NULL,
    release_group TEXT NOT NULL,
    route_key TEXT NOT NULL,
    pool_id TEXT NOT NULL,
    subject TEXT NOT NULL,
    requests_total BIGINT NOT NULL DEFAULT 0,
    requests_success BIGINT NOT NULL DEFAULT 0,
    requests_4xx BIGINT NOT NULL DEFAULT 0,
    requests_5xx BIGINT NOT NULL DEFAULT 0,
    input_tokens_sum BIGINT NOT NULL DEFAULT 0,
    output_tokens_sum BIGINT NOT NULL DEFAULT 0,
    total_tokens_sum BIGINT NOT NULL DEFAULT 0,
    reported_usage_count BIGINT NOT NULL DEFAULT 0,
    missing_usage_count BIGINT NOT NULL DEFAULT 0,
    duration_ms_sum BIGINT NOT NULL DEFAULT 0,
    ttft_ms_sum BIGINT NOT NULL DEFAULT 0,
    ttft_count BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (bucket_unix_ms, namespace, release_group, route_key, pool_id, subject)
);
CREATE INDEX IF NOT EXISTS idx_tel_rollup_bucket ON telemetry_rollup_minute (bucket_unix_ms);
`)
	return err
}

func (s *SQLiteStore) Status() Status {
	return Status{Enabled: true, Driver: sqliteDriver}
}

func (s *SQLiteStore) InsertBatch(ctx context.Context, rows []RequestLogRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return insertBatch(ctx, s.db, nil, rows)
}

func nullableInt64(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func (s *SQLiteStore) QueryLogs(ctx context.Context, filter LogFilter) (LogPage, error) {
	return queryLogs(ctx, s.db, nil, filter)
}

func nullInt64(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	out := value.Int64
	return &out
}

func (s *SQLiteStore) QueryOverview(ctx context.Context, query OverviewQuery) (OverviewResult, error) {
	return queryOverview(ctx, s.db, nil, query)
}

// QueryCallerKeyStats aggregates redacted request logs by authenticated subject.
func (s *SQLiteStore) QueryCallerKeyStats(ctx context.Context, query CallerKeyStatsQuery) (CallerKeyStatsResult, error) {
	return queryCallerKeyStats(ctx, s.db, nil, query)
}

func (s *SQLiteStore) Prune(ctx context.Context) error {
	cutoff := time.Now().UTC().AddDate(0, 0, -s.retentionDays).UnixMilli()
	for {
		result, err := s.db.ExecContext(ctx, `
DELETE FROM telemetry_request_logs
WHERE id IN (
  SELECT id FROM telemetry_request_logs
  WHERE ts_unix_ms < ?
  LIMIT 5000
)`, cutoff)
		if err != nil {
			return err
		}
		removed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if removed == 0 {
			break
		}
	}
	var count int64
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM telemetry_request_logs`).Scan(&count); err != nil {
		return err
	}
	for count > s.maxLogRows {
		result, err := s.db.ExecContext(ctx, `
DELETE FROM telemetry_request_logs
WHERE id IN (
  SELECT id FROM telemetry_request_logs ORDER BY id ASC LIMIT 5000
)`)
		if err != nil {
			return err
		}
		removed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if removed == 0 {
			break
		}
		count -= removed
	}
	rollupCutoff := time.Now().UTC().AddDate(0, 0, -s.rollupRetentionDays).UnixMilli()
	for {
		result, err := s.db.ExecContext(ctx, `
DELETE FROM telemetry_rollup_minute
WHERE bucket_unix_ms < ?
  AND rowid IN (
    SELECT rowid FROM telemetry_rollup_minute WHERE bucket_unix_ms < ? LIMIT 5000
)`, rollupCutoff, rollupCutoff)
		if err != nil {
			return err
		}
		removed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if removed == 0 {
			break
		}
	}
	return nil
}

func (s *SQLiteStore) Close(context.Context) error {
	return s.db.Close()
}
