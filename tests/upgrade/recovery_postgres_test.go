package upgrade_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // PostgreSQL driver for schema isolation.

	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
)

// TestUpgradeStateRecoveryPostgres verifies durable withdrawal and drain state
// across a Store restart with a real PostgreSQL connection.
func TestUpgradeStateRecoveryPostgres(t *testing.T) {
	base := os.Getenv("INFERBRAID_TEST_POSTGRES_DSN")
	if base == "" {
		t.Skip("SKIP: INFERBRAID_TEST_POSTGRES_DSN is not set")
	}
	dsn := isolatedUpgradePostgresDSN(t, base)
	ctx := context.Background()

	store, err := postgres.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	service := withdrawal.New(store)
	var commands int
	service.SetDispatcher(dispatcherFunc(func(withdrawal.DrainCommand) error {
		commands++
		return nil
	}))
	const operationID = "pg-recovery-upgrade"
	if _, err := service.Create(ctx, withdrawal.CreateRequest{
		ID: operationID, ReleaseGroup: "upgrade-pg", InstanceID: "dp-old",
		AdmissionGeneration: "1", SessionGeneration: "sess-1",
		IngressCoverage: []string{"l7-a", "l7-b"}, CoverageVersion: "cov-1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ConfirmIngress(ctx, operationID, withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceHandoff, CoverageVersion: "cov-1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RecordDrainReport(ctx, withdrawal.DrainReport{
		WithdrawalID: operationID, InstanceID: "dp-old",
		Draining: true, InstanceDrained: true,
	}); err != nil {
		t.Fatal(err)
	}
	if commands != 1 {
		t.Fatalf("drain commands = %d, want 1", commands)
	}
	if err := store.Close(ctx); err != nil {
		t.Fatal(err)
	}

	reopened, err := postgres.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close(context.Background()) })
	recovered := withdrawal.New(reopened)
	operation, err := recovered.Get(ctx, operationID)
	if err != nil {
		t.Fatal(err)
	}
	if !operation.LosslessComplete || operation.State != withdrawal.StateInstanceDrained {
		t.Fatalf("recovered operation = %+v", operation)
	}
	if err := recovered.MayReplace(operation); err != nil {
		t.Fatalf("recovered operation did not authorize replacement: %v", err)
	}

	db, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var pgVersion string
	if err := db.QueryRowContext(ctx, "SELECT version()").Scan(&pgVersion); err != nil {
		t.Fatal(err)
	}

	dir := os.Getenv("INFERBRAID_EVIDENCE_DIR")
	if dir == "" {
		dir = filepath.Join("out", "upgrade")
	}
	dir = validateLocalPath(t, "INFERBRAID_EVIDENCE_DIR", dir)
	if err := os.MkdirAll(filepath.Clean(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !withinLocalRoots(resolvedDir, localRoots(t)...) {
		t.Fatalf("evidence directory %q resolves outside the local roots", dir)
	}
	report := fmt.Sprintf(
		"Upgrade state recovery: PASS\nevidence=Real-deps\npostgres=%s\ndrainCommand=%d\nlossless=%t\n",
		strings.TrimSpace(pgVersion), commands, operation.LosslessComplete,
	)
	reportPath := filepath.Clean(filepath.Join(resolvedDir, "UPGRADE_RECOVERY_REPORT.md"))
	if err := os.WriteFile(reportPath, []byte(report), 0o600); err != nil { //nolint:gosec // Path is validated local; report contains only the Postgres version and counters.
		t.Fatal(err)
	}
}

func isolatedUpgradePostgresDSN(t *testing.T, base string) string {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run in reverse order, so the schema is dropped before closing db.
	t.Cleanup(func() { _ = db.Close() })
	schema := fmt.Sprintf("inferbraid_upgrade_%d", time.Now().UnixNano())
	if _, err := db.ExecContext(ctx, fmt.Sprintf("CREATE SCHEMA %q", schema)); err != nil {
		t.Fatalf("create isolated schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := db.ExecContext(ctx, fmt.Sprintf("DROP SCHEMA %q CASCADE", schema)); err != nil {
			t.Errorf("drop isolated schema: %v", err)
		}
	})

	if parsed, err := url.Parse(base); err == nil && parsed.Scheme == "postgres" {
		query := parsed.Query()
		query.Set("search_path", schema)
		parsed.RawQuery = query.Encode()
		return parsed.String()
	}
	return strings.TrimRight(base, " ") + " search_path=" + schema
}
