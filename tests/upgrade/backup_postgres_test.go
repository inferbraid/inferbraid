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

	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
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
		cmd := exec.CommandContext(ctx, "docker", args...)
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
	if strings.TrimSpace(label) != "b2" || !regexp.MustCompile(`^127\.0\.0\.1:[0-9]+$`).MatchString(addr) ||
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
	snapshot := func(a *revocations.Authority, min uint64) revocations.Snapshot {
		t.Helper()
		s, err := a.Refresh(ctx, group, min)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	revoke := func(a *revocations.Authority, r revocations.Request) revocations.Record {
		t.Helper()
		rec, err := a.Revoke(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	source := revocations.NewAuthority(open(dsn))
	seed := revocations.Request{ReleaseGroup: group, Kind: revocations.KindCredential, VersionID: "K0", RequestID: "before"}
	first := revoke(source, seed)
	before := snapshot(source, 1)
	if before.Watermark != 1 || !reflect.DeepEqual(before.Records, []revocations.Record{first}) {
		t.Fatalf("unexpected baseline: %+v", before)
	}
	dump := docker(nil, "exec", id, "pg_dump", "-U", "drill", "-d", "b2_source", "-Fc", "-n", schema)
	request := revocations.Request{ReleaseGroup: group, Kind: revocations.KindCredential, VersionID: "K1", RequestID: "after", CancelInFlight: true}
	last := revoke(source, request)
	live := snapshot(source, 2)
	if live.Watermark != 2 || !reflect.DeepEqual(live.Records, []revocations.Record{first, last}) {
		t.Fatalf("unexpected authority: %+v", live)
	}
	docker(nil, "exec", id, "createdb", "-U", "drill", "--maintenance-db=b2_source", replica)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := exec.CommandContext(cleanup, "docker", "exec", id, "dropdb", "-U", "drill", "--maintenance-db=b2_source", replica).Run(); err != nil {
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
		if view.Watermark() != 2 || !view.ValidUntil().IsZero() || !view.IsRevoked(seed.Kind, "K0") || !view.IsRevoked(request.Kind, "K1") || view.IsRevoked(request.Kind, "K2") {
			t.Fatal("replay changed revocations, watermark or freshness")
		}
	}
	// Probe request retries separately. Reissuing a request is not a ledger import.
	local := revoke(restored, request)
	expected := last
	expected.RevokedAt = local.RevokedAt
	if local != expected || local.RevokedAt.IsZero() {
		t.Fatalf("unexpected local revocation: %+v", local)
	}
	t.Logf("PostgreSQL %s: backup=1 authority=2; exact original record after reissue=%t", version, local == last)
	if err := copyStore.Close(ctx); err != nil {
		t.Fatal(err)
	}
	reopened := revocations.NewAuthority(open(parsed.String()))
	if got := snapshot(reopened, 2); !reflect.DeepEqual(got.Records, []revocations.Record{first, local}) {
		t.Fatalf("replica lost facts on reopen: %+v", got)
	}
	if revoke(reopened, seed) != first || revoke(reopened, request) != local {
		t.Fatal("request retry changed durable records")
	}
	want := revocations.Snapshot{ReleaseGroup: group, Watermark: 2, Records: []revocations.Record{first, local}}
	if got := snapshot(reopened, 2); !reflect.DeepEqual(got, want) {
		t.Fatalf("retry changed replica: %+v", got)
	}
	if !reflect.DeepEqual(snapshot(source, 2), live) {
		t.Fatal("source changed during recovery")
	}
	// Run the full equality gate when evaluating a B1 recovery implementation.
	if os.Getenv("INFERBRAID_REQUIRE_EXACT_RECOVERY") == "1" {
		if got := snapshot(reopened, 2); !reflect.DeepEqual(got, live) {
			t.Fatalf("replica differs from authority at watermark 2: recovered=%+v authoritative=%+v", got, live)
		}
	}
}
