package upgrade_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // PostgreSQL driver for schema isolation.

	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
)

type postgresRecoveryReport struct {
	Evidence       string  `json:"evidence"`
	Scenario       string  `json:"scenario"`
	ReleaseVersion string  `json:"releaseVersion"`
	RTOSeconds     float64 `json:"rtoSeconds"`
	RPOSeconds     int     `json:"rpoSeconds"`
}

// TestUpgradeStateRecoveryPostgres verifies durable withdrawal and drain state
// across a Store restart with a real PostgreSQL connection.
func TestUpgradeStateRecoveryPostgres(t *testing.T) {
	base := os.Getenv("INFERBRAID_TEST_POSTGRES_DSN")
	if base == "" {
		t.Skip("SKIP: INFERBRAID_TEST_POSTGRES_DSN is not set")
	}
	dsn := isolatedUpgradePostgresDSN(t, base)
	ctx := t.Context()

	store, err := postgres.OpenWithOptions(ctx, dsn, postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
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
	drainReport := withdrawal.DrainReport{
		WithdrawalID: operationID, InstanceID: "dp-old",
		AdmissionGeneration: "1", SessionGeneration: "sess-1", Draining: true,
	}
	draining, err := service.RecordDrainReport(ctx, drainReport)
	if err != nil {
		t.Fatal(err)
	}
	if draining.State != withdrawal.StateDraining {
		t.Fatalf("intermediate withdrawal state = %s, want %s", draining.State, withdrawal.StateDraining)
	}
	drainReport.InstanceDrained = true
	acknowledged, err := service.RecordDrainReport(ctx, drainReport)
	if err != nil {
		t.Fatal(err)
	}
	if commands != 1 {
		t.Fatalf("drain commands = %d, want 1", commands)
	}

	recoveryStarted := time.Now()
	if err := store.Close(ctx); err != nil {
		t.Fatalf("close original PostgreSQL Store: %v", err)
	}
	reopened, err := postgres.OpenWithOptions(ctx, dsn, postgres.Options{})
	if err != nil {
		t.Fatalf("reopen PostgreSQL Store: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close(context.Background()) })
	recovered := withdrawal.New(reopened)
	operation, err := recovered.Get(ctx, operationID)
	if err != nil {
		t.Fatalf("read durable withdrawal from reopened Store: %v", err)
	}
	if err := verifyRecoveredWithdrawal(operation, acknowledged); err != nil {
		t.Fatal(err)
	}
	if err := recovered.MayReplace(operation); err != nil {
		t.Fatalf("recovered operation did not authorize replacement: %v", err)
	}
	recoveryElapsed := time.Since(recoveryStarted)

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
	evidenceDir, err := os.OpenRoot(resolvedDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = evidenceDir.Close() }()

	report := postgresRecoveryReport{
		Evidence:       "Real-deps",
		Scenario:       "postgres-withdrawal-store-reopen",
		ReleaseVersion: os.Getenv("INFERBRAID_RELEASE_VERSION"),
		RTOSeconds:     recoveryElapsed.Seconds(),
		RPOSeconds:     0, // The exact latest acknowledged withdrawal was recovered.
	}
	jsonReport, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	markdown := fmt.Sprintf(`Upgrade state recovery: PASS
evidence=%s
postgres=%s
drainCommand=%d
lossless=%t
scenario=%s
releaseVersion=%q
rtoSeconds=%g
rpoSeconds=%d

RTO measures from immediately before closing the original Store through reopening
it against the same running PostgreSQL server, reading the exact latest
acknowledged withdrawal (including its audit events), and confirming replacement
may proceed. RPO is zero only for this acknowledged operation. This drill does
not measure process, database, or infrastructure failover or backup restore.
`, report.Evidence, strings.TrimSpace(pgVersion), commands, operation.LosslessComplete,
		report.Scenario, report.ReleaseVersion, report.RTOSeconds, report.RPOSeconds)
	if err := evidenceDir.WriteFile("UPGRADE_RECOVERY_REPORT.md", []byte(markdown), 0o600); err != nil {
		t.Fatalf("write Markdown recovery evidence: %v", err)
	}
	if err := evidenceDir.WriteFile("UPGRADE_RECOVERY_REPORT.json", append(jsonReport, '\n'), 0o600); err != nil {
		t.Fatalf("write JSON recovery evidence: %v", err)
	}
}

func TestRecoveredWithdrawalRequiresExactAcknowledgement(t *testing.T) {
	acknowledged := withdrawal.Operation{
		ID: "withdrawal", State: withdrawal.StateInstanceDrained, LosslessComplete: true,
		Events: []withdrawal.Event{{Type: "draining"}, {Type: "instance_drained"}},
	}
	if err := verifyRecoveredWithdrawal(acknowledged, acknowledged); err != nil {
		t.Fatalf("exact acknowledgement rejected: %v", err)
	}

	stale := acknowledged
	stale.Events = stale.Events[:1]
	if err := verifyRecoveredWithdrawal(stale, acknowledged); err == nil {
		t.Fatal("accepted a recovered withdrawal missing the latest acknowledged event")
	}
}

func verifyRecoveredWithdrawal(recovered, acknowledged withdrawal.Operation) error {
	if !recovered.LosslessComplete || recovered.State != withdrawal.StateInstanceDrained {
		return fmt.Errorf("recovered operation is not losslessly drained: %+v", recovered)
	}
	if !reflect.DeepEqual(recovered, acknowledged) {
		return fmt.Errorf("recovered withdrawal does not match the latest acknowledged operation: got %+v, want %+v",
			recovered, acknowledged)
	}
	return nil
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
