package testutil

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite" // Register the repository's SQLite test driver.
)

// TempSQLite is an isolated SQLite database removed at test cleanup.
type TempSQLite struct {
	Path string
	DSN  string
	DB   *sql.DB
}

// NewTempSQLite creates and opens a temporary SQLite database.
func NewTempSQLite(t testing.TB) *TempSQLite {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open temporary sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(context.Background()); err != nil {
		_ = db.Close()
		t.Fatalf("ping temporary sqlite: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close temporary sqlite: %v", err)
		}
	})
	return &TempSQLite{Path: path, DSN: "sqlite://" + path, DB: db}
}
