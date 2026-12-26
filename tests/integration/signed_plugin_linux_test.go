package integration_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	carrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
)

type signedScorer struct{ splitScorer }

func (s *signedScorer) Score(ctx context.Context, in *pluginv1.L2DecisionRequest) (*pluginv1.ScoreResponse, error) {
	fmt.Println("score-call")
	return s.splitScorer.Score(ctx, in)
}

func TestScorerProcess(t *testing.T) {
	path := os.Getenv("IB_SCORER_SOCKET")
	if path == "" {
		t.Skip("subprocess only")
	}
	var lc net.ListenConfig
	lis, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	scorer := &signedScorer{}
	pluginv1.RegisterPluginInfoServer(srv, scorer)
	pluginv1.RegisterL2Server(srv, scorer)
	if err := srv.Serve(lis); err != nil {
		t.Fatal(err)
	}
}

func TestSplitExternalSignedRevocation(t *testing.T) {
	if os.Getenv("IB_TEST_INSTALL") != "1" {
		t.Skip("isolated Linux container only")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.MkdirTemp("/run", "split-")
	check(err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	check(os.Chmod(root, 0o755))
	id := scorerName + "@" + scorerVersion
	dir := filepath.Join(root, id)
	check(os.Mkdir(dir, 0o755))
	socket := filepath.Join(dir, "rpc")
	binary, err := os.ReadFile("/proc/self/exe")
	check(err)
	path := filepath.Join(dir, "plugin")
	check(os.WriteFile(path, binary, 0o555)) //nolint:gosec // Read-only test executable for a separate UID.
	const uid = 19043
	check(os.Chown(dir, uid, uid))
	log, err := os.CreateTemp(root, "log")
	check(err)
	cmd := exec.CommandContext(t.Context(), path, "-test.run=^TestScorerProcess$")
	cmd.Env = []string{"IB_SCORER_SOCKET=" + socket, "GOMAXPROCS=2"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid}}
	cmd.Stdout = log
	cmd.Stderr = os.Stderr
	check(cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait(); _ = log.Close() })
	for deadline := time.Now().Add(3 * time.Second); ; {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing scorer socket")
		}
		time.Sleep(time.Millisecond)
	}
	check(os.Chown(dir, 0, 0))
	digest := func(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	check(err)
	release := carrier.ReleaseManifest{Publisher: "example", Platform: "linux/" + runtime.GOARCH, Name: scorerName, Version: scorerVersion, ImplementationID: scorerImplementation, Category: "l2", Stages: []string{"Score"}, Contract: "inferbraid.plugin.v1", SchemaSHA256: digest(nil), ArtifactSHA256: digest(binary), Dependencies: []string{}, SupportedUntil: time.Now().Add(time.Hour)}
	raw, err := json.Marshal(release)
	check(err)
	proof, err := json.Marshal(map[string]carrier.Installation{id: {Publisher: release.Publisher, PublicKey: pub, Signature: ed25519.Sign(key, raw), ApprovedDigest: digest(raw), Manifest: raw, Socket: socket, PeerUID: uid, Approvals: []carrier.MountApproval{{MountScope: capabilities.MountScope{Resource: "pool/pool-a", MountID: "pool-a-score", Namespace: "default", ReleaseGroup: integrationGroup, Stage: "Score"}, ConfigSHA256: digest(nil)}}}})
	check(err)
	catalog := fmt.Sprintf(`[{"name":%q,"version":%q,"implementationId":%q,"category":"l2","stages":["Score"],"socket":%q,"peerUid":%d}]`, scorerName, scorerVersion, scorerImplementation, socket, uid)
	runSplitRevocation(t, writeFixture(t, root, "catalog", []byte(catalog)), writeFixture(t, root, "proof", proof), func() int {
		b, err := os.ReadFile(log.Name())
		check(err)
		return bytes.Count(b, []byte("score-call"))
	})
}
