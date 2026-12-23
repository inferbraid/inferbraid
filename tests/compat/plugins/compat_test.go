package plugins_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	celcarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/cel"
	grpccarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	wasmcarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/wasm"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestOldSDKContractRejectedByNewHost(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}

	t.Parallel()
	sock := startServer(t, "legacy@v0", grpccarrier.TestHandlers{
		Describe: func(context.Context) (grpccarrier.DescribeResponse, error) {
			return grpccarrier.DescribeResponse{
				Name: "legacy", Version: "v0", ContractVersion: "inferbraid.plugin.v0",
			}, nil
		},
	})
	f := mustGRPCFactory(t, "legacy", "v0", "l1", []string{plugin.StageAdmit}, sock, nil)
	if _, err := f.Create(context.Background(), nil); err == nil {
		t.Fatal("old contract must be rejected")
	}
}

func TestIncompatibleCapabilityFailsWarmup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}

	t.Parallel()
	sock := startServer(t, "needscap@v1", grpccarrier.TestHandlers{
		Describe: func(context.Context) (grpccarrier.DescribeResponse, error) {
			return grpccarrier.DescribeResponse{
				Name: "needscap", Version: "v1",
				ContractVersion:      grpccarrier.CarrierContractVersion,
				RequiredCapabilities: []string{"host.feature.missing"},
			}, nil
		},
	})
	cfg, err := grpccarrier.ParseFactoryConfig([]byte(fmt.Sprintf(`{
		"manifest":{
			"name":"needscap","version":"v1","category":"l1","stages":["Admit"],
			"requiredCapabilities":["host.feature.missing"]
		},
		"endpoint":{"transport":"uds","address":%q,"versionId":"needscap@v1"},
		"hostCapabilities":{"host.feature.other":"1"}
	}`, sock)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := grpccarrier.NewFactory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Create(context.Background(), nil); err == nil {
		t.Fatal("missing required capability must fail warmup")
	}
}

func TestOldAndNewVersionsCoexist(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}

	t.Parallel()
	sockV1 := startServer(t, "quota@v1", grpccarrier.TestHandlers{})
	sockV2 := startServer(t, "quota@v2", grpccarrier.TestHandlers{})

	r := registry.New()
	mustRegisterGRPC(t, r, sockV1, "v1")
	mustRegisterGRPC(t, r, sockV2, "v2")

	host := pluginruntime.NewHost(r)
	snap, err := host.Prepare(context.Background(), pluginruntime.Plan{
		Revision: "rev-old",
		Mounts: []pluginruntime.MountSpec{
			{ID: "admit", PluginKey: "quota@v1", Stage: plugin.StageAdmit, Config: []byte(`{}`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Activate(snap); err != nil {
		t.Fatal(err)
	}
	refOld, err := host.Pin("admit")
	if err != nil {
		t.Fatal(err)
	}

	snap2, err := host.Prepare(context.Background(), pluginruntime.Plan{
		Revision: "rev-new",
		Mounts: []pluginruntime.MountSpec{
			{ID: "admit", PluginKey: "quota@v2", Stage: plugin.StageAdmit, Config: []byte(`{}`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Activate(snap2); err != nil {
		t.Fatal(err)
	}
	refNew, err := host.Pin("admit")
	if err != nil {
		t.Fatal(err)
	}

	oldCtx := plugin.CallContext{PluginVersionID: "quota@v1", Mode: plugin.CallModeLive, Deadline: time.Now().Add(time.Second)}
	res, err := refOld.Admit(context.Background(), oldCtx, plugin.PoolAdmitInput{
		Subject: meta.Subject{ID: "u"}, PoolID: "p", IdempotencyKey: "old-1",
	})
	if err != nil {
		t.Fatalf("old version admit: %v", err)
	}
	if res.Lease == nil {
		t.Fatal("old version lease missing")
	}
	newCtx := plugin.CallContext{PluginVersionID: "quota@v2", Mode: plugin.CallModeLive, Deadline: time.Now().Add(time.Second)}
	res2, err := refNew.Admit(context.Background(), newCtx, plugin.PoolAdmitInput{
		Subject: meta.Subject{ID: "u"}, PoolID: "p", IdempotencyKey: "new-1",
	})
	if err != nil {
		t.Fatalf("new version admit: %v", err)
	}
	if res2.Lease == nil {
		t.Fatal("new version lease missing")
	}
	refOld.Release()
	refNew.Release()
}

func TestBadBufferAndTimeout(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}

	t.Parallel()
	sock := startServer(t, "slow@v1", grpccarrier.TestHandlers{
		Score: func(ctx context.Context, _ grpccarrier.L2DecisionRequest) (grpccarrier.ScoreResponse, error) {
			select {
			case <-ctx.Done():
				return grpccarrier.ScoreResponse{}, ctx.Err()
			case <-time.After(500 * time.Millisecond):
				return grpccarrier.ScoreResponse{Scores: []grpccarrier.CandidateScoreWire{
					{CandidateID: "a", Score: 1},
				}}, nil
			}
		},
	})
	cfg, err := grpccarrier.ParseFactoryConfig([]byte(fmt.Sprintf(`{
		"manifest":{"name":"slow","version":"v1","category":"l2","stages":["Score"]},
		"endpoint":{"transport":"uds","address":%q,"versionId":"slow@v1"},
		"limits":{"defaultDeadline":50000000}
	}`, sock)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := grpccarrier.NewFactory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := f.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	ctx = plugin.WithCall(ctx, plugin.CallContext{Mode: plugin.CallModeLive, Deadline: time.Now().Add(40 * time.Millisecond)})
	if _, err := inst.(plugin.L2Scorer).Score(ctx, plugin.L2DecisionInput{Candidates: []plugin.Candidate{{ID: "a"}}}); err == nil {
		t.Fatal("expected timeout")
	}

	sock2 := startServer(t, "bad@v1", grpccarrier.TestHandlers{
		Score: func(context.Context, grpccarrier.L2DecisionRequest) (grpccarrier.ScoreResponse, error) {
			return grpccarrier.ScoreResponse{Scores: []grpccarrier.CandidateScoreWire{
				{CandidateID: "not-in-input", Score: 0.5},
			}}, nil
		},
	})
	f2 := mustGRPCFactory(t, "bad", "v1", "l2", []string{plugin.StageScore}, sock2, nil)
	inst2, err := f2.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst2.Close(context.Background()) }()
	if _, err := inst2.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{{ID: "a"}},
	}); err == nil {
		t.Fatal("illegal score must not widen hard constraints")
	}
}

func TestLeaseBearingServiceRestart(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}

	t.Parallel()
	dir := t.TempDir()
	sock := filepath.Join(dir, "quota.sock")
	srv := &grpccarrier.Server{VersionID: "quota@v1"}
	ln, err := srv.ListenAndServe("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)

	f := mustGRPCFactory(t, "quota", "v1", "l1",
		[]string{plugin.StageAdmit, plugin.StageRenewLease, plugin.StageReleaseLease, plugin.StageOnFinish},
		sock, nil)
	inst, err := f.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := plugin.WithCall(context.Background(), plugin.CallContext{
		PluginVersionID: "quota@v1", Mode: plugin.CallModeLive, Deadline: time.Now().Add(time.Second),
	})
	res, err := inst.(plugin.L1Admittor).Admit(ctx, plugin.PoolAdmitInput{
		Subject: meta.Subject{ID: "u"}, PoolID: "p", IdempotencyKey: "lease-1",
	})
	if err != nil || res.Lease == nil {
		t.Fatalf("admit: %v %+v", err, res)
	}
	lease := *res.Lease

	srv.Stop()
	_ = ln.Close()
	_ = os.Remove(sock)
	srv2 := &grpccarrier.Server{VersionID: "quota@v1"}
	ln2, err := srv2.ListenAndServe("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv2.Stop(); _ = ln2.Close() })
	time.Sleep(20 * time.Millisecond)

	_ = inst.Close(context.Background())
	inst2, err := f.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst2.Close(context.Background()) }()
	if err := inst2.(plugin.L1Admittor).ReleaseLease(ctx, lease, lease.IdempotencyKey); err != nil {
		t.Fatalf("release after restart: %v", err)
	}
	badCtx := plugin.WithCall(context.Background(), plugin.CallContext{
		PluginVersionID: "quota@v2", Mode: plugin.CallModeLive,
	})
	if err := inst2.(plugin.L1Admittor).ReleaseLease(badCtx, lease, lease.IdempotencyKey); err == nil {
		t.Fatal("new version must not finish old version cleanup on pinned endpoint")
	}
}

func TestStageVectorAcrossCarriers(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}

	t.Parallel()
	candidates := []plugin.Candidate{
		{ID: "a", Attrs: map[string]string{"weight": "1"}},
		{ID: "b", Attrs: map[string]string{"weight": "0.25"}},
	}

	celFactory, err := celcarrier.NewFactory(celcarrier.Config{
		Manifest:   celcarrier.Manifest{Name: "cel-score", Version: "v1", Category: string(plugin.CategoryL2)},
		Stage:      plugin.StageScore,
		Expression: `parseDouble(candidate["weight"])`,
	})
	if err != nil {
		t.Fatal(err)
	}
	celInst, err := celFactory.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	celScores, err := celInst.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{
		PoolID: "p", Candidates: candidates,
	})
	if err != nil {
		t.Fatal(err)
	}

	sock := startServer(t, "grpc-score@v1", grpccarrier.TestHandlers{
		Score: func(_ context.Context, req grpccarrier.L2DecisionRequest) (grpccarrier.ScoreResponse, error) {
			out := grpccarrier.ScoreResponse{}
			for _, c := range req.Candidates {
				var score float64
				_, _ = fmt.Sscanf(c.Attrs["weight"], "%f", &score)
				out.Scores = append(out.Scores, grpccarrier.CandidateScoreWire{CandidateID: c.ID, Score: score})
			}
			return out, nil
		},
	})
	grpcInst, err := mustGRPCFactory(t, "grpc-score", "v1", "l2", []string{plugin.StageScore}, sock, map[string]any{
		"supportsShadow": true, "supportsExplain": true,
	}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = grpcInst.Close(context.Background()) }()
	grpcScores, err := grpcInst.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{
		PoolID: "p", Candidates: candidates,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(celScores.Scores) != len(grpcScores.Scores) {
		t.Fatalf("score cardinality mismatch cel=%d grpc=%d", len(celScores.Scores), len(grpcScores.Scores))
	}
	for i := range celScores.Scores {
		if celScores.Scores[i].CandidateID != grpcScores.Scores[i].CandidateID ||
			celScores.Scores[i].Score != grpcScores.Scores[i].Score {
			t.Fatalf("vector mismatch at %d: cel=%+v grpc=%+v", i, celScores.Scores[i], grpcScores.Scores[i])
		}
	}

	shadowCtx := plugin.WithCall(context.Background(), plugin.CallContext{Mode: plugin.CallModeShadow})
	if _, err := grpcInst.(plugin.L2Scorer).Score(shadowCtx, plugin.L2DecisionInput{Candidates: candidates}); err != nil {
		t.Fatalf("shadow score should be allowed: %v", err)
	}

	modPath := filepath.Join(t.TempDir(), "fixture.wasm")
	mod := wasmcarrier.FixtureModule()
	if err := os.WriteFile(modPath, mod, 0o600); err != nil {
		t.Fatal(err)
	}
	wasmFactory, err := wasmcarrier.NewFactory(wasmcarrier.Config{
		Manifest: wasmcarrier.Manifest{
			Name: "fixture", Version: "v1", Category: string(plugin.CategoryL2), Stages: []string{plugin.StageScore},
		},
		Artifact: wasmcarrier.Artifact{
			SourceURI: modPath, Digest: wasmcarrier.DigestOf(mod), SigningPolicy: wasmcarrier.SigningPolicyNone,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	wasmInst, err := wasmFactory.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wasmInst.Close(context.Background()) }()
	wasmScores, err := wasmInst.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{Candidates: candidates})
	if err != nil {
		t.Fatal(err)
	}
	if len(wasmScores.Scores) != 0 {
		t.Fatalf("fixture wasm should return missing scores, got %+v", wasmScores.Scores)
	}
}

func startServer(t *testing.T, versionID string, handlers grpccarrier.TestHandlers) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "plugin.sock")
	srv := &grpccarrier.Server{VersionID: versionID, Handlers: handlers}
	ln, err := srv.ListenAndServe("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Stop(); _ = ln.Close(); _ = os.Remove(sock) })
	time.Sleep(20 * time.Millisecond)
	return sock
}

func mustRegisterGRPC(t *testing.T, r *registry.Registry, sock, version string) {
	t.Helper()
	cfg, err := grpccarrier.ParseFactoryConfig([]byte(fmt.Sprintf(`{
		"manifest":{"name":"quota","version":%q,"category":"l1","stages":["Admit","RenewLease","ReleaseLease","OnFinish"]},
		"endpoint":{"transport":"uds","address":%q,"versionId":%q}
	}`, version, sock, "quota@"+version)))
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginruntime.RegisterGRPC(r, cfg); err != nil {
		t.Fatal(err)
	}
}

func mustGRPCFactory(t *testing.T, name, version, category string, stages []string, sock string, extra map[string]any) *grpccarrier.Factory {
	t.Helper()
	_ = extra
	stageJSON := ""
	for i, s := range stages {
		if i > 0 {
			stageJSON += ","
		}
		stageJSON += fmt.Sprintf("%q", s)
	}
	shadow := ""
	if extra != nil {
		if v, ok := extra["supportsShadow"]; ok && v == true {
			shadow = `,"supportsShadow":true,"supportsExplain":true`
		}
	}
	cfg, err := grpccarrier.ParseFactoryConfig([]byte(fmt.Sprintf(`{
		"manifest":{"name":%q,"version":%q,"category":%q,"stages":[%s]%s},
		"endpoint":{"transport":"uds","address":%q,"versionId":%q}
	}`, name, version, category, stageJSON, shadow, sock, name+"@"+version)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := grpccarrier.NewFactory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return f
}
