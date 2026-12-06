// Package mysql implements the shared control-plane Store SPI with MySQL.
package mysql

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"

	"github.com/inferbraid/inferbraid/internal/control/store/sqlstore"
)

const migrationLockName = "inferbraid_store_migrations"

//go:embed migrations/*.sql
var migrations embed.FS

// Store is a MySQL-backed shared Store.
type Store = sqlstore.Store

// Options configures the MySQL store.
type Options = sqlstore.Options

// Open connects to MySQL and applies pending Store migrations.
func Open(dsn string) (*Store, error) {
	return OpenWithOptions(context.Background(), dsn, Options{})
}

// OpenWithOptions connects to MySQL with explicit options.
func OpenWithOptions(ctx context.Context, dsn string, options Options) (*Store, error) {
	if dsn == "" {
		return nil, errors.New("mysql: empty dsn")
	}
	config, err := mysqlDriver.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("mysql: parse dsn: %w", err)
	}
	config.ParseTime = true
	config.MultiStatements = false
	db, err := sql.Open("mysql", config.FormatDSN())
	if err != nil {
		return nil, fmt.Errorf("mysql: open: %w", err)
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
		Name: "mysql",
		Placeholder: func(int) string {
			return "?"
		},
		IsConflict: func(err error) bool {
			var mysqlError *mysqlDriver.MySQLError
			return errors.As(err, &mysqlError) && mysqlError.Number == 1062
		},
		AcquireMigrationLock: func(ctx context.Context, conn *sql.Conn) error {
			var acquired sql.NullInt64
			if err := conn.QueryRowContext(
				ctx,
				"SELECT GET_LOCK(?, 30)",
				migrationLockName,
			).Scan(&acquired); err != nil {
				return err
			}
			if !acquired.Valid || acquired.Int64 != 1 {
				return errors.New("mysql: migration lock was not acquired")
			}
			return nil
		},
		ReleaseMigrationLock: func(ctx context.Context, conn *sql.Conn) error {
			var released sql.NullInt64
			return conn.QueryRowContext(
				ctx,
				"SELECT RELEASE_LOCK(?)",
				migrationLockName,
			).Scan(&released)
		},
		EnsureMigrationsTable: `
CREATE TABLE IF NOT EXISTS store_schema_migrations (
  version BIGINT NOT NULL PRIMARY KEY,
  phase VARCHAR(32) NOT NULL,
  checksum CHAR(64) NOT NULL,
  applied_at DATETIME(6) NOT NULL
) ENGINE=InnoDB`,
		TransactionalDDL: false,
	}
}
