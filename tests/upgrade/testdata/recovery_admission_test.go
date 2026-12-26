package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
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
	id := os.Getenv("INFERBRAID_TEST_RECOVERY_CONTAINER")
	base := os.Getenv(postgresDSNEnv)
	if !regexp.MustCompile("^[a-f0-9]{64}$").MatchString(id) {
		t.Fatal("run recovery-admission.sh")
	}
	docker := func(input []byte, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "docker", args...)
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
	launch := func(t *testing.T, uri string, cert *testutil.TestCertificates) (*processHandle, string, string) {
		opt := cpOptions
		opt.StoreDSN = uri
		opt.TLSCertFile, opt.TLSKeyFile, opt.TLSCAFile = cert.ServerCertPath, cert.ServerKeyPath, cert.CAPath
		cp, admin, control := startControlProcess(t, opt, "drill-cp")
		waitProcessStatus(t, mtlsClient(cert.ClientTLSConfigWithURIs(t, peerURI+"probe")), admin+"/readyz", cp, 200)
		return cp, admin, control
	}
	cp, adminURL, control := launch(t, dsn, old)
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
	writer := machineClient(t, old)
	refs := putDeclarations(t, writer, adminURL, startMock(t, mock))
	refs.Entry = putDeclaration(t, writer, adminURL+"/admin/v1/namespaces/default/entries/chat", refs.Entry, struct {
		adminv1.EntrySpec
		AuthMode string `json:"authMode"`
	}{AuthMode: "public", EntrySpec: adminv1.EntrySpec{
		ReleaseGroup: integrationGroup, Listener: "data", Host: "chat.example.test", PathPrefix: "/", MatchMode: "by_model", Protocol: adminv1.PluginMount{Active: "openai-chat@builtin"},
		PrimaryAuth: &adminv1.PluginMount{Active: "api-key@builtin", Config: json.RawMessage(`{"useGlobalKeys":true,"keys":{"fixture-split-caller-key":"second-user"}}`)}}})
	rev := publish(t, writer, adminURL, "before-backup", "", refs).CandidateRevision
	waitAdminJSON(t, admin, adminURL+"/admin/v1/status", "committed before backup", func(s controlStatus) bool { return rev != "" && s.CommittedRevision == rev })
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
	point := revocations.RecoveryPoint{ReleaseGroup: integrationGroup, Generation: "frozen", Watermark: 2}
	t.Logf("PostgreSQL %s source watermark=2 callerGeneration=%d", version, keys.Generation)
	for _, name := range []string{"missing_ledger", "missing_checkpoint", "ledger_only", "old_root", "wrong_ack", "caught_up"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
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
					t.Fatal("accepted missing evidence")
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
			// Keep the independent CallerKey mutation explicit. The revocation
			// ledger has no copy of the original conditional delete command.
			if !missing && name != "ledger_only" {
				if err := callerkeys.NewAuthority(st).Delete(ctx, "default", "k1", key.Meta.Revision); err != nil {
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
			keysCurrent := reflect.DeepEqual(currentKeys, keys)
			if !missing && !keysCurrent {
				t.Error("CallerKey snapshot behind surviving authority")
			}
			_, _, control := launch(t, uri, current)
			link := &mixedLink{wrongAppliedSession: name == "wrong_ack", refresh: make(chan syncv1.Refresh, 32)}
			if name != "old_root" {
				control = link.start(t, current, control)
			}
			opt := dataPlaneOptions(t, mixedDP, integrationGroup, control, current)
			if name == "old_root" {
				opt.TLSCAFile = old.CAPath
				assertTLSRejected(t, mtlsClient(old.ClientTLSConfig()), opt.ControlURL+"/healthz", true)
			}
			dp, endpoint := startDataProcess(t, opt)
			waitProcessStatus(t, data, endpoint+"/healthz", dp, 200)
			deadline := time.Now().Add(3 * time.Second)
			for !link.granted.Load() && !link.staleApplied.Load() && time.Now().Before(deadline) {
				time.Sleep(25 * time.Millisecond)
			}
			time.Sleep(250 * time.Millisecond)
			m := sessionEvidenceReader(t, uri)().Members[mixedDP]
			ready, err := data.Get(endpoint + "/readyz")
			if err != nil {
				t.Fatal(err)
			}
			_ = ready.Body.Close()
			t.Logf("state=%s generation=%s grant=%t staleACK=%t ready=%d", m.State, m.AdmissionGeneration, link.granted.Load(), link.staleApplied.Load(), ready.StatusCode)
			if name == "wrong_ack" && !link.staleApplied.Load() {
				t.Error("missing stale_session Applied NACK")
			}
			if name == "old_root" && m.SessionGeneration != "" {
				t.Error("unexpected session with untrusted CP certificate")
			}
			if missing || !keysCurrent || name == "old_root" || name == "wrong_ack" {
				if link.granted.Load() || m.AdmissionGeneration != "" || ready.StatusCode != 503 {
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
