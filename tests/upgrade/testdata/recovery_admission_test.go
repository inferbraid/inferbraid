package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
)

// TestRecoveryAdmission probes actual split processes even when offline import
// rejects evidence. All listeners, identities and database copies are disposable.
func TestRecoveryAdmission(t *testing.T) {
	id, base, version, docker := drillPostgres(t)
	dsn := isolatedPostgresDSN(t, base)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	old := testutil.NewTestCertificates(t)
	current := testutil.NewTestCertificates(t)
	cpOptions := app.ServeOptions{Mode: "cp", Production: true, ReleaseGroup: integrationGroup,
		WrappingKeyFile:   writeFixture(t, dir, "wrapping.key", bytes.Repeat([]byte{0x42}, 32)),
		AdminTokenFile:    writeFixture(t, dir, "admin.token", []byte(adminToken)),
		OperatorTokenFile: writeFixture(t, dir, "operator.token", []byte(operatorToken))}
	launch := func(t *testing.T, uri string, cert *testutil.TestCertificates, socket, generation string) (*processHandle, string, string) {
		opt := cpOptions
		opt.StoreDSN = uri
		opt.RecoverySocket, opt.RecoveryGeneration = socket, generation
		opt.TLSCertFile, opt.TLSKeyFile, opt.TLSCAFile = cert.ServerCertPath, cert.ServerKeyPath, cert.CAPath
		cp, admin, control := startControlProcess(t, opt, "drill-cp")
		return cp, admin, control
	}
	cp, adminURL, control := launch(t, dsn, old, "", "")
	waitProcessStatus(t, mtlsClient(old.ClientTLSConfigWithURIs(t, peerURI+"probe")), adminURL+"/readyz", cp, 200)
	admin := mtlsClient(old.ClientTLSConfigWithURIs(t, peerURI+"admin"))
	assertStoreDriver(t, admin, adminURL, "postgres")
	keyURL := adminURL + "/admin/v1/namespaces/default/caller-keys/k1"
	res := adminRequest(t, admin, "PUT", keyURL, "", map[string]string{"subject": "first-user"})
	var key adminv1.CallerKeyWriteResponse
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&key) != nil || key.Secret == "" || key.Meta.Revision == "" {
		t.Fatalf("K1 creation status=%d", res.StatusCode)
	}
	_ = res.Body.Close()
	revoke := func(n int) {
		res := adminRequest(t, admin, "POST", adminURL+"/admin/v1/revocations", "", adminv1.RevocationRequest{RequestID: fmt.Sprintf("marker-%d", n), Kind: "credential", VersionID: fmt.Sprintf("default/marker@%d", n), ReleaseGroup: integrationGroup})
		defer res.Body.Close()
		var record adminv1.Revocation
		if res.StatusCode != 202 || json.NewDecoder(res.Body).Decode(&record) != nil || record.Watermark != fmt.Sprint(n) {
			t.Fatalf("marker %d status=%d", n, res.StatusCode)
		}
	}
	revoke(1)
	mock := mockopenai.New()
	rev := publishRecoveryPlan(t, old, admin, adminURL, startMock(t, mock))
	dump := docker(nil, "exec", id, "pg_dump", "-U", "drill", "-d", "b2_source", "-Fc", "-n", parsed.Query().Get("search_path"))
	data := &http.Client{Timeout: 3 * time.Second}
	probe := func(t *testing.T, endpoint, name, token string, want int) {
		t.Helper()
		before := mock.ChatRequests.Load()
		req := splitInferenceRequest(t, endpoint, token)
		res, err := data.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		calls := mock.ChatRequests.Load() - before
		t.Logf("%s HTTP=%d upstream=%d", name, res.StatusCode, calls)
		if res.StatusCode != want || (want == 200 && calls != 1) || (want != 200 && calls != 0) {
			t.Errorf("%s expected HTTP %d and matching upstream count", name, want)
		}
	}
	dp, endpoint := startDataProcess(t, dataPlaneOptions(t, "baseline", integrationGroup, control, old))
	waitProcessStatus(t, data, endpoint+"/readyz", dp, 200)
	probe(t, endpoint, "baseline K1", key.Secret, 200)
	probe(t, endpoint, "baseline K2", callerToken, 200)
	res = adminRequest(t, admin, "DELETE", keyURL, key.Meta.Revision, nil)
	_ = res.Body.Close()
	if res.StatusCode != 204 {
		t.Fatalf("K1 delete=%d", res.StatusCode)
	}
	revoke(2)
	stopProcess(t, dp)
	stopProcess(t, cp)
	open := func(t *testing.T, uri string) *postgres.Store {
		st, err := postgres.OpenWithOptions(t.Context(), uri, postgres.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close(context.Background()) })
		return st
	}
	source := open(t, dsn)
	keys, err := callerkeys.NewAuthority(source).Snapshot(t.Context())
	if err != nil || len(keys.Keys) != 0 || keys.Generation == 0 {
		t.Fatalf("deleted key snapshot: %v", err)
	}
	live, err := revocations.NewAuthority(source).Refresh(t.Context(), integrationGroup, 2)
	if err != nil || live.Watermark != 2 || len(live.Records) != 2 {
		t.Fatalf("source revocation history: %v", err)
	}
	// Freeze both checkpoints before any target is created. The witness
	// always reads from the surviving source, never the restored database.
	const generation = "frozen"
	keyPoint, err := callerkeys.ReadRecoveryPoint(t.Context(), source)
	if err != nil || keyPoint.Generation != keys.Generation || keyPoint.Digest == [sha256.Size]byte{} {
		t.Fatalf("invalid source CallerKey checkpoint: %v", err)
	}
	point := revocations.RecoveryPoint{ReleaseGroup: integrationGroup, Generation: generation, Watermark: live.Watermark}
	t.Logf("PostgreSQL %s source watermark=2 callerGeneration=%d", version, keys.Generation)
	for _, name := range []string{"missing_ledger", "missing_checkpoint", "ledger_only", "old_root", "wrong_ack", "caught_up"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			trusted, err := app.ReadRecoveryCheckpoint(t.Context(), source, integrationGroup, generation, current.CAPath)
			if err != nil {
				t.Fatalf("read trusted checkpoint: %v", err)
			}
			db := "drill_" + name
			docker(nil, "exec", id, "createdb", "-U", "drill", "--maintenance-db=b2_source", db)
			docker(dump, "exec", "-i", id, "pg_restore", "-U", "drill", "--single-transaction", "-d", db)
			u := *parsed
			u.Path = "/" + db
			uri := u.String()
			st := open(t, uri)
			prior, err := revocations.NewAuthority(st).Snapshot(ctx, integrationGroup)
			if err != nil || prior.Watermark != 1 || !reflect.DeepEqual(prior.Records, live.Records[:1]) {
				t.Fatalf("unexpected backup prefix: %v", err)
			}
			checkpoint := point
			authority := source
			missing := strings.HasPrefix(name, "missing_")
			if name == "missing_ledger" {
				authority = open(t, dsn)
				if err := authority.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if name == "missing_checkpoint" {
				checkpoint = revocations.RecoveryPoint{}
			}
			ledger, err := revocations.ReadOfflineLedger(ctx, authority, checkpoint)
			if missing {
				if err == nil || ledger != nil {
					t.Error("accepted missing evidence")
				}
				t.Logf("offline rejection: %v", err)
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if err := ledger.RestoreOffline(ctx, st, point, release.NewCoordinator(integrationGroup, st, nil).AdvanceRevocationWatermarkTx); err != nil {
					t.Fatal(err)
				}
			}
			restoreKeys := !missing && name != "ledger_only"
			if restoreKeys {
				if err := callerkeys.RestoreOffline(ctx, source, st, keyPoint); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.Close(ctx); err != nil {
				t.Fatal(err)
			}
			reopened := open(t, uri)
			currentKeys, err := callerkeys.NewAuthority(reopened).Snapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			wm := release.NewCoordinator(integrationGroup, reopened, nil).Snapshot().RevocationWatermark
			want := uint64(2)
			if missing {
				want = 1
			}
			if wm != want {
				t.Fatalf("gate watermark=%d want=%d", wm, want)
			}
			history, err := revocations.NewAuthority(reopened).Refresh(ctx, integrationGroup, wm)
			if err != nil || history.Watermark != wm || !reflect.DeepEqual(history.Records, live.Records[:wm]) {
				t.Fatalf("reopened history mismatch: %v", err)
			}
			t.Logf("reopened gate=%d callerGeneration=%d", wm, currentKeys.Generation)
			observed, err := callerkeys.ReadRecoveryPoint(ctx, reopened)
			if err != nil {
				t.Fatal(err)
			}
			if restoreKeys {
				if observed != keyPoint || !reflect.DeepEqual(currentKeys, keys) {
					t.Error("restored CallerKey history differs from trusted source")
				}
			} else if observed.Generation >= keyPoint.Generation || reflect.DeepEqual(currentKeys, keys) {
				t.Error("expected a stale CallerKey copy before startup")
			}
			// A challenge must reach the frozen source, including the closed
			// handle case. Absence of a checkpoint omits both startup options.
			var cpSocket, cpGeneration string
			var done <-chan error
			if name != "missing_checkpoint" {
				cpGeneration = generation
				cpSocket, done = startRecoveryWitness(t, authority, trusted)
			}
			// Keep both TLS legs operational under the old CA. The independently
			// pinned current root must prevent admission even if both peers agree.
			cert := current
			if name == "old_root" {
				cert = old
			}
			recoveredCP, recoveredAdmin, control := launch(t, uri, cert, cpSocket, cpGeneration)
			cpProbe := mtlsClient(cert.ClientTLSConfigWithURIs(t, peerURI+"probe"))
			waitProcessStatus(t, cpProbe, control+"/healthz", recoveredCP, http.StatusOK)
			if done != nil {
				select {
				case witnessErr := <-done:
					t.Logf("witness generation=%s source_verified=%t", generation, witnessErr == nil)
					if (witnessErr != nil) != (name == "missing_ledger") {
						t.Errorf("unexpected witness result: %v", witnessErr)
					}
				case <-time.After(3 * time.Second):
					t.Error("CP did not consume one-shot witness")
				}
			}
			reader := mtlsClient(cert.ClientTLSConfigWithURIs(t, peerURI+"admin"))
			assertStoreDriver(t, reader, recoveredAdmin, "postgres")
			blocked := missing || name == "ledger_only" || name == "old_root"
			wantReady := http.StatusOK
			if blocked {
				wantReady = http.StatusServiceUnavailable
			}
			cpReady, err := probeGET(t, cpProbe, recoveredAdmin+"/readyz")
			if err != nil {
				t.Fatal(err)
			}
			_ = cpReady.Body.Close()
			t.Logf("CP control health=200 Admin read=200 ready=%d", cpReady.StatusCode)
			if cpReady.StatusCode != wantReady {
				t.Errorf("CP readiness=%d want=%d", cpReady.StatusCode, wantReady)
			}
			link := &mixedLink{wrongAppliedSession: name == "wrong_ack", expectExchangeDenied: blocked, refresh: make(chan syncv1.Refresh, 32)}
			if name == "old_root" {
				assertTLSRejected(t, mtlsClient(current.ClientTLSConfig()), control+"/healthz", true)
			}
			opt := dataPlaneOptions(t, mixedDP, integrationGroup, link.start(t, cert, control), cert)
			dp, endpoint := startDataProcess(t, opt)
			waitProcessStatus(t, data, endpoint+"/healthz", dp, 200)
			deadline := time.Now().Add(3 * time.Second)
			for !link.granted.Load() && !link.staleApplied.Load() && time.Now().Before(deadline) {
				time.Sleep(25 * time.Millisecond)
			}
			time.Sleep(250 * time.Millisecond)
			m := sessionEvidenceReader(t, uri)().Members[mixedDP]
			ready, err := probeGET(t, data, endpoint+"/readyz")
			if err != nil {
				t.Fatal(err)
			}
			_ = ready.Body.Close()
			t.Logf("CP exchange=%d DP state=%q session=%q admission=%q grant=%t staleACK=%t ready=%d", link.exchangeStatus.Load(), m.State, m.SessionGeneration, m.AdmissionGeneration, link.granted.Load(), link.staleApplied.Load(), ready.StatusCode)
			if !blocked && link.exchangeStatus.Load() != http.StatusOK {
				t.Error("expected successful CP exchange")
			}
			if name == "wrong_ack" && !link.staleApplied.Load() {
				t.Error("missing stale_session Applied NACK")
			}
			if blocked && m.SessionGeneration != "" {
				t.Error("unexpected session during recovery fence")
			}
			if name == "wrong_ack" && (m.SessionGeneration == "" || m.AppliedRevision != "") {
				t.Error("expected a session without an accepted Apply")
			}
			// Retry the same revocation to check writes without advancing the gate.
			write := adminRequest(t, reader, http.MethodPost, recoveredAdmin+"/admin/v1/revocations", "", adminv1.RevocationRequest{
				RequestID: "marker-2", Kind: "credential", VersionID: "default/marker@2", ReleaseGroup: integrationGroup})
			_ = write.Body.Close()
			t.Logf("Admin write=%d", write.StatusCode)
			if blocked && (write.StatusCode != 503 || link.exchangeStatus.Load() != 503) || !blocked && write.StatusCode != 202 {
				t.Error("unexpected management or exchange result")
			}
			if got := release.NewCoordinator(integrationGroup, reopened, nil).Snapshot().RevocationWatermark; got != wm {
				t.Errorf("write changed gate to %d", got)
			}
			if after, err := callerkeys.ReadRecoveryPoint(ctx, reopened); err != nil || after != observed {
				t.Error("CallerKey state changed after startup")
			}
			if name != "caught_up" {
				if link.granted.Load() || m.AdmissionGeneration != "" || m.AdmissionRevision != "" || m.State == "Ready" || ready.StatusCode != 503 {
					t.Error("unsafe recovery admission")
				}
				probe(t, endpoint, "K1", key.Secret, 503)
				probe(t, endpoint, "K2", callerToken, 503)
			} else {
				p := link.proof.Load()
				if !m.admitted(rev) || ready.StatusCode != 200 || p == nil || p.Watermark == nil || *p.Watermark != 2 || p.Grant.SessionGeneration != m.SessionGeneration || p.Grant.AdmissionGeneration != m.AdmissionGeneration || p.Grant.Revision != rev {
					t.Error("no matching recovered proof")
				}
				probe(t, endpoint, "K1", key.Secret, 401)
				probe(t, endpoint, "K2", callerToken, 200)
				link.waitFloor(t, m.SessionGeneration, 0, 2)
				link.waitFloor(t, m.SessionGeneration, 2, 2)
			}
		})
	}
}

// Keep Unix paths short on Darwin and isolate each one-shot witness.
func recoverySocketDir(t *testing.T) string {
	t.Helper()
	witnessDir, err := os.MkdirTemp("/tmp", "ib-r4-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(witnessDir); err != nil {
			t.Error(err)
		}
	})

	if err := os.Chmod(witnessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return witnessDir
}

func startRecoveryWitness(t *testing.T, source *postgres.Store, trusted app.RecoveryCheckpoint) (path string, result <-chan error) {
	t.Helper()
	witnessDir := recoverySocketDir(t)
	socket := filepath.Join(witnessDir, "source.sock")
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	t.Cleanup(func() { _ = listener.Close() })
	go func() { done <- app.ServeRecoveryWitness(t.Context(), listener, source, trusted) }()
	return socket, done
}

func drillPostgres(t *testing.T) (containerID, dsn, serverVersion string, runDocker func([]byte, ...string) []byte) {
	t.Helper()
	id := os.Getenv("INFERBRAID_TEST_RECOVERY_CONTAINER")
	base := os.Getenv(postgresDSNEnv)
	if !regexp.MustCompile("^[a-f0-9]{64}$").MatchString(id) {
		t.Fatal("run recovery-admission.sh")
	}
	docker := func(input []byte, args ...string) []byte {
		t.Helper()
		switch args[0] {
		case "port", "inspect", "exec":
		default:
			t.Fatalf("invalid Docker operation %q", args[0])
		}
		cmd := exec.CommandContext(t.Context(), "docker", args...) // #nosec G702 -- Fixed drill operations, validated hex IDs and generated database names passed as argv.
		cmd.Stdin = bytes.NewReader(input)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	addr := strings.TrimSpace(string(docker(nil, "port", id, "5432/tcp")))
	label := strings.TrimSpace(string(docker(nil, "inspect", "--format", `{{index .Config.Labels "inferbraid.recovery"}}`, id)))
	if label != "b2" || !regexp.MustCompile(`^127\.0\.0\.1:\d+$`).MatchString(addr) || base != "postgres://drill@"+addr+"/b2_source?sslmode=disable" {
		t.Fatal("expected dedicated loopback container")
	}
	version := strings.TrimSpace(string(docker(nil, "exec", id, "psql", "-U", "drill", "-d", "b2_source", "-Atc", "SHOW server_version_num")))
	if !strings.HasPrefix(version, "16") {
		t.Fatal("expected PostgreSQL 16")
	}
	return id, base, version, docker
}

func publishRecoveryPlan(t *testing.T, cert *testutil.TestCertificates, admin *http.Client, adminURL, upstream string) string {
	t.Helper()
	writer := machineClient(t, cert)
	refs := putDeclarations(t, writer, adminURL, upstream)
	refs.Entry = putDeclaration(t, writer, adminURL+"/admin/v1/namespaces/default/entries/chat", refs.Entry, struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{AuthMode: "public", EntrySpec: adminv1.EntrySpec{
		ReleaseGroup: integrationGroup, Listener: "data", Host: "chat.example.test", PathPrefix: "/", MatchMode: "by_model", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		PrimaryAuth: &adminv1.PluginMount{Active: "api-key@builtin", Config: json.RawMessage(`{"useGlobalKeys":true,"keys":{"fixture-split-caller-key":"second-user"}}`)}}})
	rev := publish(t, writer, adminURL, "before-backup", "", refs).CandidateRevision
	waitAdminJSON(t, admin, adminURL+"/admin/v1/status", "committed before backup", func(s controlStatus) bool { return rev != "" && s.CommittedRevision == rev })
	return rev
}
