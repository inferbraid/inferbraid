package upgrade_test

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// TestPostgresBackupRevocationReplay keeps the original Store as the surviving
// authority. The restored copy remains offline throughout the drill.
func TestPostgresBackupRevocationReplay(t *testing.T) {
	id := os.Getenv("INFERBRAID_TEST_RECOVERY_CONTAINER")
	base := os.Getenv("INFERBRAID_TEST_POSTGRES_DSN")
	if id == "" {
		if os.Getenv("INFERBRAID_REQUIRE_EXACT_RECOVERY") == "1" {
			t.Fatal("exact recovery requires the dedicated PostgreSQL container")
		}
		t.Skip("SKIP: set INFERBRAID_TEST_RECOVERY_CONTAINER and INFERBRAID_TEST_POSTGRES_DSN for the dedicated PostgreSQL 16 drill")
	}
	if !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(id) {
		t.Fatal("expected a full container ID")
	}
	ctx := t.Context()
	docker := func(input []byte, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", args...) // #nosec G702 -- Full hex container ID and generated schema, no shell.
		cmd.Stdin = bytes.NewReader(input)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("docker %s: %v: %s", args[0], err, stderr.String())
		}
		return string(out)
	}
	label := docker(nil, "inspect", "--format", `{{index .Config.Labels "inferbraid.recovery"}}`, id)
	addr := strings.TrimSpace(docker(nil, "port", id, "5432/tcp"))
	if strings.TrimSpace(label) != "b2" || !regexp.MustCompile(`^127\.0\.0\.1:\d+$`).MatchString(addr) ||
		base != "postgres://drill@"+addr+"/b2_source?sslmode=disable" {
		t.Fatal("expected the dedicated b2 container and its exact loopback source DSN")
	}
	version := strings.TrimSpace(docker(nil, "exec", id, "psql", "-U", "drill", "-d", "b2_source", "-Atc", "SHOW server_version_num"))
	if !strings.HasPrefix(version, "16") {
		t.Fatalf("expected PostgreSQL 16, got %s", version)
	}
	dsn := isolatedUpgradePostgresDSN(t, base)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := parsed.Query().Get("search_path")
	replica := "copy_" + schema
	open := func(uri string) *postgres.Store {
		t.Helper()
		st, err := postgres.OpenWithOptions(ctx, uri, postgres.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close(context.Background()) })
		return st
	}
	const group = "backup-drill"
	snapshot := func(a *revocations.Authority, minimum uint64) revocations.Snapshot {
		t.Helper()
		s, err := a.Refresh(ctx, group, minimum)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	revoke := func(a *revocations.Authority, r revocations.Request) revocations.Record {
		t.Helper()
		rec, err := a.RevokeWithActor(ctx, r, "operator")
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	origin := open(dsn)
	source := revocations.NewAuthority(origin)
	admin.AttachRevocationAudit(source, origin)
	source.SetWatermarkAdvancer(release.NewCoordinator(group, origin, nil).AdvanceRevocationWatermarkTx)
	seed := revocations.Request{ReleaseGroup: group, Kind: revocations.KindCredential, VersionID: "K0", RequestID: "before"}
	first := revoke(source, seed)
	before := snapshot(source, 1)
	if before.Watermark != 1 || !reflect.DeepEqual(before.Records, []revocations.Record{first}) {
		t.Fatalf("unexpected baseline: %+v", before)
	}
	dump := docker(nil, "exec", id, "pg_dump", "-U", "drill", "-d", "b2_source", "-Fc", "-n", schema)
	request := revocations.Request{ReleaseGroup: group, Kind: revocations.KindCredential, VersionID: "K1", RequestID: "after", CancelInFlight: true, HardDeadline: time.Now().UTC().Add(time.Minute), Reason: "retired"}
	last := revoke(source, request)
	repeat := request
	repeat.RequestID = "later"
	repeat.CancelInFlight = false
	repeat.HardDeadline = time.Time{}
	latest := revoke(source, repeat)
	if !latest.CancelInFlight || latest.HardDeadline != request.HardDeadline {
		t.Fatal("weaker request cleared cancellation")
	}
	live := snapshot(source, 3)
	if live.Watermark != 3 || !reflect.DeepEqual(live.Records, []revocations.Record{first, latest}) {
		t.Fatalf("unexpected authority: %+v", live)
	}
	docker(nil, "exec", id, "createdb", "-U", "drill", "--maintenance-db=b2_source", replica)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(cleanup, "docker", "exec", id, "dropdb", "-U", "drill", "--maintenance-db=b2_source", replica) // #nosec G702 -- Validated container ID and generated database name.
		if err := cmd.Run(); err != nil {
			t.Errorf("drop recovery copy: %v", err)
		}
	})
	docker([]byte(dump), "exec", "-i", id, "pg_restore", "-U", "drill", "--single-transaction", "-d", replica)
	parsed.Path = "/" + replica
	copyStore := open(parsed.String())
	restored := revocations.NewAuthority(copyStore)
	stale := snapshot(restored, 0)
	if !reflect.DeepEqual(stale, before) {
		t.Fatalf("restored snapshot differs from backup: %+v", stale)
	}
	if _, err := restored.Refresh(ctx, group, live.Watermark); !errors.Is(err, revocations.ErrStaleWatermark) {
		t.Fatalf("stale refresh: %v", err)
	}
	view := revocations.NewView(group, nil)
	if err := view.ApplyPush(stale); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := view.ApplyPush(snapshot(source, live.Watermark)); err != nil {
			t.Fatal(err)
		}
		if err := view.Renew(stale, time.Now().Add(time.Minute)); !errors.Is(err, revocations.ErrStaleWatermark) {
			t.Fatalf("stale renewal: %v", err)
		}
		if view.Watermark() != 3 || !view.ValidUntil().IsZero() || !view.IsRevoked(seed.Kind, "K0") || !view.IsRevoked(request.Kind, "K1") || view.IsRevoked(request.Kind, "K2") {
			t.Fatal("replay changed revocations, watermark or freshness")
		}
	}
	point := revocations.RecoveryPoint{ReleaseGroup: group, Generation: "frozen-1", Watermark: 3}
	ledger, err := revocations.ReadOfflineLedger(ctx, origin, point)
	if err != nil {
		t.Fatal(err)
	}
	gate := release.NewCoordinator(group, copyStore, nil).AdvanceRevocationWatermarkTx
	beforeCopy := recoveryObjects(t, copyStore)
	failure := errors.New("injected failure after gate write")
	err = ledger.RestoreOffline(ctx, copyStore, point, func(ctx context.Context, tx store.Txn, g string, w uint64) error {
		if err := gate(ctx, tx, g, w); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) || !reflect.DeepEqual(recoveryObjects(t, copyStore), beforeCopy) {
		t.Fatalf("incomplete rollback: %v", err)
	}
	if err := ledger.RestoreOffline(ctx, copyStore, point, gate); err != nil {
		t.Fatal(err)
	}
	after := recoveryObjects(t, copyStore)
	if err := copyStore.Close(ctx); err != nil {
		t.Fatal(err)
	}
	db := open(parsed.String())
	coordinator := release.NewCoordinator(group, db, nil)
	if coordinator.Snapshot().RevocationWatermark != 3 {
		t.Fatal("release gate did not survive reopen")
	}
	if err := ledger.RestoreOffline(ctx, db, point, coordinator.AdvanceRevocationWatermarkTx); err != nil {
		t.Fatal(err)
	}
	reopened := revocations.NewAuthority(db)
	admin.AttachRevocationAudit(reopened, db)
	if revoke(reopened, seed) != first || revoke(reopened, request) != last || revoke(reopened, repeat) != latest {
		t.Fatal("retry changed historical records")
	}
	if !reflect.DeepEqual(after, recoveryObjects(t, db)) {
		t.Fatal("duplicate recovery or retry mutated durable state")
	}
	if !reflect.DeepEqual(snapshot(reopened, 3), live) || !reflect.DeepEqual(snapshot(source, 3), live) {
		t.Fatal("exact snapshot mismatch")
	}
	for key, obj := range recoveryObjects(t, origin) {
		if key.Kind == "revocation_state" || key.Kind == "revocation_audit" {
			if !reflect.DeepEqual(after[key], obj) {
				t.Fatalf("exact %s mismatch", key.Kind)
			}
		}
	}
	t.Logf("PostgreSQL %s: exact ledger, audit and retries verified at watermark 3", version)
}

func recoveryObjects(t *testing.T, db *postgres.Store) map[store.Key]store.Object {
	t.Helper()
	objects, err := db.List(t.Context(), store.ListFilter{Namespace: "_system"})
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[store.Key]store.Object)
	for _, obj := range objects {
		out[obj.Key] = obj
	}
	return out
}
