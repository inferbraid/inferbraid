package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"testing/fstest"

	_ "modernc.org/sqlite"
)

func TestMigrationInterruptionRecoversFromLastRecordedVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := sql.Open("sqlite", t.TempDir()+"/migration.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	dialect := migrationTestDialect()
	interrupted := fstest.MapFS{
		"migrations/001_expand.sql": {
			Data: []byte("CREATE TABLE IF NOT EXISTS expanded (id INTEGER PRIMARY KEY);"),
		},
		"migrations/002_migrate.sql": {
			Data: []byte("THIS IS AN INJECTED MIGRATION FAILURE;"),
		},
		"migrations/003_contract.sql": {
			Data: []byte("CREATE INDEX IF NOT EXISTS expanded_id_idx ON expanded(id);"),
		},
	}
	if err := migrate(ctx, db, dialect, interrupted); err == nil {
		t.Fatal("interrupted migration unexpectedly succeeded")
	}
	assertMigrationVersions(t, db, []int64{1})

	recovered := fstest.MapFS{
		"migrations/001_expand.sql": interrupted["migrations/001_expand.sql"],
		"migrations/002_migrate.sql": {
			Data: []byte("CREATE TABLE IF NOT EXISTS migrated (id INTEGER PRIMARY KEY);"),
		},
		"migrations/003_contract.sql": interrupted["migrations/003_contract.sql"],
	}
	if err := migrate(ctx, db, dialect, recovered); err != nil {
		t.Fatalf("recover migration: %v", err)
	}
	assertMigrationVersions(t, db, []int64{1, 2, 3})
}

func TestMigrationRejectsChangedAppliedVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := sql.Open("sqlite", t.TempDir()+"/checksum.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	dialect := migrationTestDialect()
	initial := fstest.MapFS{
		"migrations/001_expand.sql": {
			Data: []byte("CREATE TABLE IF NOT EXISTS expanded (id INTEGER PRIMARY KEY);"),
		},
	}
	if err := migrate(ctx, db, dialect, initial); err != nil {
		t.Fatal(err)
	}
	changed := fstest.MapFS{
		"migrations/001_expand.sql": {
			Data: []byte("CREATE TABLE IF NOT EXISTS changed (id INTEGER PRIMARY KEY);"),
		},
	}
	if err := migrate(ctx, db, dialect, changed); err == nil {
		t.Fatal("changed migration checksum unexpectedly accepted")
	}
}

func migrationTestDialect() Dialect {
	return Dialect{
		Name: "migration-test",
		Placeholder: func(int) string {
			return "?"
		},
		IsConflict: func(error) bool {
			return false
		},
		AcquireMigrationLock: func(context.Context, *sql.Conn) error {
			return nil
		},
		ReleaseMigrationLock: func(context.Context, *sql.Conn) error {
			return nil
		},
		EnsureMigrationsTable: `
CREATE TABLE IF NOT EXISTS store_schema_migrations (
  version INTEGER PRIMARY KEY,
  phase TEXT NOT NULL,
  checksum TEXT NOT NULL,
  applied_at TEXT NOT NULL
)`,
		TransactionalDDL: true,
	}
}

func assertMigrationVersions(t *testing.T, db *sql.DB, want []int64) {
	t.Helper()
	rows, err := db.QueryContext(
		context.Background(),
		"SELECT version FROM store_schema_migrations ORDER BY version",
	)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []int64
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			t.Fatal(err)
		}
		got = append(got, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("migration versions = %v, want %v", got, want)
	}
}
