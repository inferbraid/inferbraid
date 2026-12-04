// Package postgres implements the shared control-plane Store SPI with PostgreSQL.
package postgres

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // PostgreSQL database/sql driver registration

	"github.com/inferbraid/inferbraid/internal/control/store/sqlstore"
)

const migrationLockID int64 = 0x494e464252414944

//go:embed migrations/*.sql
var migrations embed.FS

// Store is a PostgreSQL-backed shared Store.
type Store = sqlstore.Store

// Options configures the PostgreSQL store.
type Options = sqlstore.Options

// Open connects to PostgreSQL and applies pending Store migrations.
func Open(dsn string) (*Store, error) {
	return OpenWithOptions(context.Background(), dsn, Options{})
}

// OpenWithOptions connects to PostgreSQL with explicit options.
func OpenWithOptions(ctx context.Context, dsn string, options Options) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("postgres: empty dsn")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("postgres: open: %w", err)
	}
	db.SetConnMaxLifetime(30 * time.Minute)
	store, err := sqlstore.Open(ctx, db, dialect(), migrations, options)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func dialect() sqlstore.Dialect {
	return sqlstore.Dialect{
		Name: "postgres",
		Placeholder: func(index int) string {
			return fmt.Sprintf("$%d", index)
		},
		IsConflict: func(err error) bool {
			var pgError *pgconn.PgError
			return errors.As(err, &pgError) && pgError.Code == "23505"
		},
		AcquireMigrationLock: func(ctx context.Context, conn *sql.Conn) error {
			_, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", migrationLockID)
			return err
		},
		ReleaseMigrationLock: func(ctx context.Context, conn *sql.Conn) error {
			_, err := conn.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", migrationLockID)
			return err
		},
		EnsureMigrationsTable: `
CREATE TABLE IF NOT EXISTS store_schema_migrations (
  version BIGINT PRIMARY KEY,
  phase VARCHAR(32) NOT NULL,
  checksum CHAR(64) NOT NULL,
  applied_at TIMESTAMPTZ NOT NULL
)`,
		TransactionalDDL: true,
	}
}
