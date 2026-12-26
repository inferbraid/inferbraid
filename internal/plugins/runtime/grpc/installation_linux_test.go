package grpccarrier_test

import (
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
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	host "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	carrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

type fakeProtoPickerServer struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedL2Server
	onPick func(*pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error)
}

func (fakeProtoPickerServer) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{
		Name:             "demo-pick",
		Version:          "v1",
		ImplementationId: "test/demo-pick/1",
		Category:         string(plugin.CategoryL2),
		Runtime:          string(plugin.RuntimeGRPC),
		Stages:           []string{plugin.StagePick},
		ContractVersion:  "inferbraid.plugin.v1",
		CarrierVersion:   "inferbraid.plugin.v1",
	}, nil
}

func (fakeProtoPickerServer) ValidateConfig(context.Context, *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (s fakeProtoPickerServer) Pick(_ context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error) {
	return s.onPick(req)
}

type installationPeer struct {
	fakeProtoPickerServer
	mode string
}

func (p installationPeer) Describe(ctx context.Context, in *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	d, err := p.fakeProtoPickerServer.Describe(ctx, in)
	switch p.mode {
	case "identity":
		d.ImplementationId = "other"
	case "stage":
		d.Stages = []string{plugin.StageScore}
	case "capability":
		d.RequiredCapabilities = []string{"unknown"}
	case "permission":
		d.Permissions = []string{"network"}
	}
	return d, err
}
func (p installationPeer) ValidateConfig(context.Context, *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: p.mode != "config"}, nil
}

func TestInstallationPeer(t *testing.T) {
	path := os.Getenv("IB_TEST_SOCKET")
	if path == "" {
		t.Skip("subprocess only")
	}
	var lc net.ListenConfig
	lis, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	p := installationPeer{mode: os.Getenv("IB_TEST_MODE")}
	p.onPick = func(req *pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error) {
		fmt.Println("decision")
		if req.GetPoolId() == "slow" {
			time.Sleep(time.Second)
		}
		return &pluginv1.PickResponse{CandidateId: string(req.GetConfig())}, nil
	}
	pluginv1.RegisterPluginInfoServer(srv, p)
	pluginv1.RegisterL2Server(srv, p)
	if err := srv.Serve(lis); err != nil {
		t.Fatal(err)
	}
}

// Run only in an isolated container with a private /run and procfs access.
func TestSignedInstallation(t *testing.T) {
	if os.Getenv("IB_TEST_INSTALL") != "1" {
		t.Skip("requires isolated Linux fixture")
	}
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.MkdirTemp("/run", "ib-")
	check(err)
	defer os.RemoveAll(root)
	check(os.Chmod(root, 0o755))
	dir := filepath.Join(root, "demo-pick@v1")
	check(os.Mkdir(dir, 0o755))
	path := filepath.Join(dir, "plugin")
	socket := filepath.Join(dir, "rpc")
	binary, err := os.ReadFile("/proc/self/exe")
	check(err)
	check(os.WriteFile(path, binary, 0o555)) //nolint:gosec // Read-only test executable for a separate UID.
	other := filepath.Join(dir, "other")
	check(os.WriteFile(other, binary, 0o555)) //nolint:gosec // Read-only test executable for a separate UID.
	const uid = 19042
	var cmd *exec.Cmd
	stop := func() {
		if cmd != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			cmd = nil
			_ = os.Remove(socket)
		}
	}
	defer stop()
	log, err := os.CreateTemp(root, "calls")
	check(err)
	defer log.Close()
	start := func(mode string) {
		t.Helper()
		stop()
		check(os.Chown(dir, uid, uid))
		exe := path
		if mode == "impostor" {
			exe = other
		}
		cmd = exec.CommandContext(ctx, exe, "-test.run=^TestInstallationPeer$")
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid}}
		cmd.Env = []string{"IB_TEST_SOCKET=" + socket, "IB_TEST_MODE=" + mode, "GOMAXPROCS=2"}
		cmd.Stdout = log
		cmd.Stderr = os.Stderr
		check(cmd.Start())
		for deadline := time.Now().Add(3 * time.Second); ; {
			if _, err := os.Stat(socket); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("peer failed to start")
			}
			time.Sleep(time.Millisecond)
		}
		check(os.Chown(dir, 0, 0))
	}
	calls := func() int { b, err := os.ReadFile(log.Name()); check(err); return strings.Count(string(b), "decision") }
	f, err := carrier.NewProtobufFactory(plugin.Manifest{Name: "demo-pick", Version: "v1", ImplementationID: "test/demo-pick/1", Category: plugin.CategoryL2, Stages: []string{plugin.StagePick}}, socket, uid)
	check(err)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	check(err)
	m := f.Manifest()
	release := carrier.ReleaseManifest{Publisher: "example", Platform: "linux/" + runtime.GOARCH, Name: m.Name, Version: m.Version, ImplementationID: m.ImplementationID, Category: string(m.Category), Stages: m.Stages, Contract: m.ContractVersion, SchemaSHA256: sum(nil), ArtifactSHA256: sum(binary), Dependencies: []string{}, SupportedUntil: time.Now().Add(time.Hour)}
	raw, err := json.Marshal(release)
	check(err)
	scope := capabilities.MountScope{Resource: "pool/demo", MountID: "1", Namespace: "authorized", ReleaseGroup: "local", Stage: plugin.StagePick}
	secondScope := scope
	secondScope.MountID = "2"
	a := carrier.Installation{Publisher: "example", PublicKey: pub, Manifest: raw, Signature: ed25519.Sign(key, raw), ApprovedDigest: sum(raw), Socket: socket, PeerUID: uid, Approvals: []carrier.MountApproval{{MountScope: scope, ConfigSHA256: sum([]byte("1"))}, {MountScope: secondScope, ConfigSHA256: sum([]byte("2"))}}}
	records, err := json.Marshal(map[string]carrier.Installation{m.Key(): a})
	check(err)
	proof := filepath.Join(root, "proof")
	check(os.WriteFile(proof, records, 0o400))
	approved, err := carrier.ReadInstallations(proof)
	check(err)
	check(f.BindInstallation(approved[m.Key()]))

	reg := registry.New()
	reg.MustRegister(f)
	h := host.NewHost(reg)
	defer h.Close(context.Background())
	mount := host.MountSpec{Resource: scope.Resource, Namespace: "authorized", ID: "1", PluginKey: m.Key(), Carrier: m.Runtime, Category: m.Category, Stage: plugin.StagePick, ImplementationID: f.PlanIdentity(), Config: []byte("1"), Required: true}
	second := mount
	second.ID = "2"
	second.Config = []byte("2")
	prepare := func(specs ...host.MountSpec) error {
		s, err := h.Prepare(ctx, host.Plan{ReleaseGroup: scope.ReleaseGroup, Revision: "r", Mounts: specs})
		if err != nil {
			return err
		}
		return h.Activate(s)
	}
	reject := func(spec host.MountSpec) {
		t.Helper()
		if prepare(spec) == nil {
			t.Fatal("unexpected activation")
		}
	}
	start("good")
	if _, err := h.Prepare(ctx, host.Plan{ReleaseGroup: "other", Revision: "r", Mounts: []host.MountSpec{mount}}); err == nil {
		t.Fatal("cross-group approval")
	}
	drift := mount
	drift.ID = "2"
	reject(drift)
	drift = mount
	drift.Resource = "pool/other"
	reject(drift)
	drift = mount
	drift.Namespace = "other"
	reject(drift)
	drift = mount
	drift.Config = []byte("3")
	reject(drift)
	drift = mount
	drift.ImplementationID = m.ImplementationID
	reject(drift)
	check(os.Chmod(dir, 0o777))
	reject(mount)
	check(os.Chmod(dir, 0o755))
	check(prepare(mount, second))
	old, err := h.Pin("1")
	check(err)
	defer old.Release()
	two, err := h.Pin("2")
	check(err)
	defer two.Release()
	pick := func(ctx context.Context, r *host.Ref, pool string) (string, error) {
		out, err := r.Pick(ctx, plugin.CallContext{}, plugin.L2DecisionInput{PoolID: pool, Candidates: []plugin.Candidate{{ID: "1"}, {ID: "2"}}})
		return out.CandidateID, err
	}
	var wg sync.WaitGroup
	before := time.Now()
	for id, r := range map[string]*host.Ref{"1": old, "2": two} {
		wg.Go(func() {
			for range 100 {
				if got, err := pick(ctx, r, "fast"); err != nil || got != id {
					t.Errorf("config %s got %s: %v", id, got, err)
					return
				}
			}
		})
	}
	wg.Wait()
	t.Logf("200 concurrent UDS picks in %s", time.Since(before))
	if calls() != 200 {
		t.Fatal(calls())
	}
	if _, err := pick(ctx, two, strings.Repeat("x", (4<<20)+1)); err == nil || calls() != 200 {
		t.Fatal("oversized request reached peer")
	}
	short, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if _, err := pick(short, old, "slow"); err == nil {
		t.Fatal("timeout ignored")
	}
	count := calls()
	for _, mode := range []string{"impostor", "identity", "stage", "capability", "permission", "config", "good"} {
		start(mode)
		if _, err := pick(ctx, old, "fast"); err == nil {
			t.Fatal("old instance reconnected")
		}
		if mode != "good" {
			reject(mount)
		}
		if calls() != count {
			t.Fatalf("decision before Prepare: %s", mode)
		}
	}
	check(prepare(mount))
	fresh, err := h.Pin("1")
	check(err)
	defer fresh.Release()
	if got, err := pick(ctx, fresh, "fast"); err != nil || got != "1" {
		t.Fatal(got, err)
	}
	if _, err := pick(ctx, old, "fast"); err == nil || calls() != count+1 {
		t.Fatal("retired request switched peer")
	}
	stop()
	check(os.WriteFile(path, append(binary, 0), 0o555)) //nolint:gosec // Executable drift fixture.
	start("good")
	reject(mount)
}
