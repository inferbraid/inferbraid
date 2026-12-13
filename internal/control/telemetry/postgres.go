package telemetry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // register the pgx database/sql driver
)

const postgresDriver = "postgres"

// PostgresOptions configures the dedicated telemetry database.
type PostgresOptions struct {
	DSN             string
	RetentionDays   int
	MaxLogRows      int64
	RollupRetention int
}

var _ Store = (*PostgresStore)(nil)

// PostgresStore persists telemetry facts in dedicated PostgreSQL tables,
// separate from the authoritative control-plane configuration store.
type PostgresStore struct {
	db                  *sql.DB
	retentionDays       int
	rollupRetentionDays int
	maxLogRows          int64
}

// OpenPostgres connects to a dedicated telemetry DSN and creates its tables.
func OpenPostgres(ctx context.Context, opts PostgresOptions) (*PostgresStore, error) {
	dsn := strings.TrimSpace(opts.DSN)
	if dsn == "" {
		return nil, errors.New("telemetry: empty postgres dsn")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("telemetry: open postgres: %w", err)
	}
	db.SetConnMaxLifetime(30 * time.Minute)
	store := &PostgresStore{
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
	if err := store.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *PostgresStore) migrate(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS telemetry_request_logs (
    id BIGSERIAL PRIMARY KEY,
    ts_unix_ms BIGINT NOT NULL,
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
    duration_ms BIGINT NOT NULL DEFAULT 0,
    ttft_ms BIGINT NOT NULL DEFAULT 0,
    usage_availability TEXT NOT NULL DEFAULT 'missing',
    usage_semantics TEXT NOT NULL DEFAULT '',
    input_tokens BIGINT,
    output_tokens BIGINT,
    total_tokens BIGINT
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

func (s *PostgresStore) Status() Status {
	return Status{Enabled: true, Driver: postgresDriver}
}

func (s *PostgresStore) InsertBatch(ctx context.Context, rows []RequestLogRow) error {
	return insertBatch(ctx, s.db, postgresPlaceholders, rows)
}

func (s *PostgresStore) QueryLogs(ctx context.Context, filter LogFilter) (LogPage, error) {
	return queryLogs(ctx, s.db, postgresPlaceholders, filter)
}

func (s *PostgresStore) QueryOverview(ctx context.Context, query OverviewQuery) (OverviewResult, error) {
	return queryOverview(ctx, s.db, postgresPlaceholders, query)
}

// QueryCallerKeyStats aggregates redacted request logs by authenticated subject.
func (s *PostgresStore) QueryCallerKeyStats(ctx context.Context, query CallerKeyStatsQuery) (CallerKeyStatsResult, error) {
	return queryCallerKeyStats(ctx, s.db, postgresPlaceholders, query)
}

func (s *PostgresStore) Prune(ctx context.Context) error {
	cutoff := time.Now().UTC().AddDate(0, 0, -s.retentionDays).UnixMilli()
	for {
		result, err := s.db.ExecContext(ctx, `
DELETE FROM `+detailTable+`
WHERE id IN (SELECT id FROM `+detailTable+` WHERE ts_unix_ms < $1 LIMIT 5000)`, cutoff)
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
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+detailTable).Scan(&count); err != nil {
		return err
	}
	for count > s.maxLogRows {
		result, err := s.db.ExecContext(ctx, `
DELETE FROM `+detailTable+`
WHERE id IN (SELECT id FROM `+detailTable+` ORDER BY id ASC LIMIT 5000)`)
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
DELETE FROM `+rollupTable+`
WHERE ctid IN (SELECT ctid FROM `+rollupTable+` WHERE bucket_unix_ms < $1 LIMIT 5000)`, rollupCutoff)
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

func (s *PostgresStore) Close(context.Context) error {
	return s.db.Close()
}
