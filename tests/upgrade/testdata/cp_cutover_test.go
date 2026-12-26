package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

// TestCPCutover exercises manual fencing with a surviving source, no election.
func TestCPCutover(t *testing.T) {
	ctx := t.Context()
	id, base, version, docker := drillPostgres(t)
	target := os.Getenv("INFERBRAID_TEST_TARGET_CONTAINER")
	if target == id || !regexp.MustCompile("^[a-f0-9]{64}$").MatchString(target) {
		t.Fatal("expected separate target container")
	}
	addr := strings.TrimSpace(string(docker(nil, "port", target, "5432/tcp")))
	label := strings.TrimSpace(string(docker(nil, "inspect", "--format", `{{index .Config.Labels "inferbraid.recovery"}}`, target)))
	if label != "b2" || !regexp.MustCompile(`^127\.0\.0\.1:\d+$`).MatchString(addr) {
		t.Fatal("expected dedicated target on loopback")
	}
	sql := func(container, query string) string {
		t.Helper()
		return strings.TrimSpace(string(docker(nil, "exec", container, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "drill", "-d", "b2_source", "-Atc", query)))
	}
	if sql(target, "SHOW server_version_num") != version {
		t.Fatal("target PostgreSQL version mismatch")
	}
	dsn := isolatedPostgresDSN(t, base)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := u.Query().Get("search_path")
	sql(id, "CREATE ROLE old_writer LOGIN; ALTER SCHEMA "+schema+" OWNER TO old_writer")
	u.User = url.User("old_writer")
	dir := t.TempDir()
	cert := testutil.NewTestCertificates(t)
	opts := app.ServeOptions{Mode: "cp", Production: true, ReleaseGroup: integrationGroup,
		TLSCertFile: cert.ServerCertPath, TLSKeyFile: cert.ServerKeyPath, TLSCAFile: cert.CAPath,
		WrappingKeyFile:   writeFixture(t, dir, "wrapping.key", bytes.Repeat([]byte{0x42}, 32)),
		AdminTokenFile:    writeFixture(t, dir, "admin.token", []byte(adminToken)),
		OperatorTokenFile: writeFixture(t, dir, "operator.token", []byte(operatorToken))}
	a, c := reserveAddress(t), reserveAddress(t)
	old := opts
	old.ServiceID, old.StoreDSN, old.AdminListen, old.ControlListen = "source-cp", u.String(), a.Addr().String(), c.Addr().String()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child, kill := context.WithCancel(ctx)
	defer kill()
	cp := runControlledChild(child, t, bin, old, a, c)
	probe := mtlsClient(cert.ClientTLSConfigWithURIs(t, peerURI+"probe"))
	admin := mtlsClient(cert.ClientTLSConfigWithURIs(t, peerURI+"admin"))
	data := &http.Client{Timeout: 3 * time.Second}
	origin := "https://" + old.AdminListen
	waitProcessStatus(t, probe, origin+"/readyz", cp, 200)
	const path = "/admin/v1/namespaces/default/caller-keys/k1"
	res := adminRequest(t, admin, "PUT", origin+path, "", map[string]string{"subject": "first-user"})
	var key adminv1.CallerKeyWriteResponse
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&key) != nil || key.Secret == "" || key.Meta.Revision == "" {
		t.Fatal("create K1")
	}
	res.Body.Close()
	marker := func(endpoint string, n, want int) {
		t.Helper()
		res := adminRequest(t, admin, "POST", endpoint+"/admin/v1/revocations", "", adminv1.RevocationRequest{RequestID: fmt.Sprintf("switch-%d", n), Kind: "credential", VersionID: fmt.Sprintf("default/switch@%d", n), ReleaseGroup: integrationGroup})
		defer res.Body.Close()
		var record adminv1.Revocation
		if res.StatusCode != want || want == 202 && (json.NewDecoder(res.Body).Decode(&record) != nil || record.Watermark != fmt.Sprint(n)) {
			t.Fatalf("marker %d HTTP=%d watermark=%s", n, res.StatusCode, record.Watermark)
		}
	}
	marker(origin, 1, 202)
	mock := mockopenai.New()
	rev := publishRecoveryPlan(t, cert, admin, origin, startMock(t, mock))
	ids := []string{"dp-1", "dp-2"}
	children := make([]*processHandle, 0, len(ids))
	for _, name := range ids {
		dp, endpoint := startDataProcess(t, dataPlaneOptions(t, name, integrationGroup, "https://"+old.ControlListen, cert))
		children = append(children, dp)
		waitProcessStatus(t, data, endpoint+"/readyz", dp, 200)
		assertInference(t, data, endpoint, mock, key.Secret, upstreamModelA)
	}
	initial := waitControlStatus(t, sessionEvidenceReader(t, dsn), admin, origin, "source pair admitted", func(s controlStatus) bool { return s.admitted(rev) })
	dump := func() []byte {
		return docker(nil, "exec", id, "pg_dump", "-U", "drill", "-d", "b2_source", "-Fc", "-n", schema)
	}
	stale := dump()
	res = adminRequest(t, admin, "DELETE", origin+path, key.Meta.Revision, nil)
	res.Body.Close()
	if res.StatusCode != 204 {
		t.Fatalf("K1 delete HTTP=%d", res.StatusCode)
	}
	marker(origin, 2, 202)
	start := time.Now()
	kill()
	select {
	case exit := <-cp.process.Exited():
		var e *exec.ExitError
		if !errors.As(exit.Err, &e) || e.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("unexpected CP exit: %v", exit.Err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("CP did not exit")
	}
	sql(id, "ALTER ROLE old_writer NOLOGIN")
	fenced := func() {
		t.Helper()
		if sql(id, "SELECT rolcanlogin, (SELECT count(*) FROM pg_stat_activity WHERE usename='old_writer') FROM pg_roles WHERE rolname='old_writer'") != "f|0" {
			t.Fatal("old writer not fenced")
		}
	}
	fenced()
	t.Logf("+%s PG=%s SIGKILL confirmed, old writer NOLOGIN sessions=0", time.Since(start), version)
	for _, dp := range children {
		stopProcess(t, dp)
	}
	open := func(uri string) *postgres.Store {
		st, err := postgres.OpenWithOptions(ctx, uri, postgres.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close(context.Background()) })
		return st
	}
	source := open(dsn)
	point := func(st *postgres.Store) app.RecoveryCheckpoint {
		p, err := app.ReadRecoveryCheckpoint(ctx, st, integrationGroup, "cutover", cert.CAPath)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	trusted := point(source)
	if trusted.State.Revision != rev || trusted.State.Watermark != 2 || trusted.State.Keys.Generation != 3 {
		t.Fatalf("source revision match=%t watermark=%d keys=%d", trusted.State.Revision == rev, trusted.State.Watermark, trusted.State.Keys.Generation)
	}
	frozen := dump()
	t.Logf("+%s frozen revision=%s revocations=2 keys=3", time.Since(start), rev)
	restore := func(name string, archive []byte) string {
		docker(nil, "exec", target, "createdb", "-U", "drill", "--maintenance-db=b2_source", name)
		docker(archive, "exec", "-i", target, "pg_restore", "-U", "drill", "--single-transaction", "--no-owner", "--no-acl", "-d", name)
		return "postgres://drill@" + addr + "/" + name + "?" + u.RawQuery
	}
	launch := func(uri string, ready int) (*processHandle, string, string) {
		t.Helper()
		fenced()
		opt := opts
		socket, done := startRecoveryWitness(t, source, trusted)
		opt.StoreDSN, opt.RecoverySocket, opt.RecoveryGeneration = uri, socket, trusted.Generation
		proc, adminURL, control := startControlProcess(t, opt, "target-cp")
		waitProcessStatus(t, probe, control+"/healthz", proc, 200)
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing frozen witness")
		}
		assertHTTPStatus(t, probe, adminURL+"/readyz", "", ready)
		assertStoreDriver(t, admin, adminURL, "postgres")
		return proc, adminURL, control
	}
	lag := restore("lagging", stale)
	prior := point(open(lag))
	if prior.State.Watermark != 1 || prior.State.Keys.Generation != 2 {
		t.Fatal("expected stale copy")
	}
	blocked, blockedAdmin, blockedControl := launch(lag, 503)
	marker(blockedAdmin, 3, 503)
	link := &mixedLink{expectExchangeDenied: true, refresh: make(chan syncv1.Refresh, 32)}
	denied, endpoint := startDataProcess(t, dataPlaneOptions(t, mixedDP, integrationGroup, link.start(t, cert, blockedControl), cert))
	waitProcessStatus(t, data, endpoint+"/readyz", denied, 503)
	deadline := time.Now().Add(3 * time.Second)
	for link.exchangeStatus.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	assertSplitBlocked(t, data, endpoint, mock)
	if link.exchangeStatus.Load() != 503 || link.granted.Load() || point(open(lag)).State != prior.State {
		t.Fatal("stale copy admitted or mutated")
	}
	stopProcess(t, denied)
	stopProcess(t, blocked)
	t.Logf("+%s stale 1/2 CP ready/write/exchange and DP inference=503 upstream=0", time.Since(start))
	uri := restore("confirmed", frozen)
	st := open(uri)
	if point(st).State != trusted.State {
		t.Fatal("frozen copy mismatch")
	}
	_, adminURL, control := launch(uri, 200)
	marker(adminURL, 2, 202)
	if point(st).State != trusted.State {
		t.Fatal("last confirmed request not deduplicated")
	}
	marker(adminURL, 3, 202)
	after := point(st)
	if after.State.Watermark != 3 || after.State.Keys != trusted.State.Keys || after.State.Revision != rev || after.State.PlanDigest != trusted.State.PlanDigest {
		t.Fatal("target write or readback mismatch")
	}
	t.Logf("+%s confirmed copy ready=200 retry=2 new write=3 keys=3", time.Since(start))
	links := map[string]*mixedLink{}
	for _, name := range ids {
		l := &mixedLink{refresh: make(chan syncv1.Refresh, 32)}
		links[name] = l
		dp, endpoint := startDataProcess(t, dataPlaneOptions(t, name, integrationGroup, l.startFor(t, cert, control, name), cert))
		waitProcessStatus(t, data, endpoint+"/readyz", dp, 200)
		assertInference(t, data, endpoint, mock, key.Secret, "")
		assertInference(t, data, endpoint, mock, callerToken, upstreamModelA)
	}
	current := waitControlStatus(t, sessionEvidenceReader(t, uri), admin, adminURL, "fresh target sessions", func(s controlStatus) bool { return s.admitted(rev) && s.sessionsChangedSince(initial) })
	fenced()
	if point(source).State != trusted.State || mock.ChatRequests.Load() != 4 {
		t.Fatal("source changed or unexpected inference count")
	}
	for _, name := range ids {
		p := links[name].proof.Load()
		m := current.member(name)
		if p == nil || p.Watermark == nil || *p.Watermark != 3 || p.Grant.SessionGeneration != m.SessionGeneration || p.Grant.AdmissionGeneration != m.AdmissionGeneration || p.Grant.Revision != rev || p.Grant.PlanDigest != trusted.State.PlanDigest {
			t.Fatalf("%s admission proof mismatch", name)
		}
		t.Logf("+%s %s session %s -> %s watermark=3 K1=401/0 K2=200/1", time.Since(start), name, initial.member(name).SessionGeneration, current.member(name).SessionGeneration)
	}
}
