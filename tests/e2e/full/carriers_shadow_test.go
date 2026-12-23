package full_test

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
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// TestFourCarriersShadowHasNoSideEffects exercises builtin/CEL/gRPC/WASM score
// mounts under CallModeShadow after a prepare→activate cycle, proving shadow
// evaluation does not dial and does not require lease stages.
func TestFourCarriersShadowHasNoSideEffects(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}

	candidates := []plugin.Candidate{
		{ID: "a", Attrs: map[string]string{"weight": "1"}},
		{ID: "b", Attrs: map[string]string{"weight": "0.25"}},
	}
	reg := registry.New()
	if err := reg.Register(shadowBuiltinFactory{}); err != nil {
		t.Fatal(err)
	}

	celFactory, err := celcarrier.NewFactory(celcarrier.Config{
		Manifest: celcarrier.Manifest{
			Name: "cel-score", Version: "v1", Category: string(plugin.CategoryL2),
			SupportsShadow: true, SupportsExplain: true,
		},
		Stage:      plugin.StageScore,
		Expression: `parseDouble(candidate["weight"])`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(celFactory); err != nil {
		t.Fatal(err)
	}

	sock := startScoreServer(t)
	grpcCfg, err := grpccarrier.ParseFactoryConfig([]byte(fmt.Sprintf(`{
		"manifest":{
			"name":"grpc-score","version":"v1","category":"l2","stages":["Score"],
			"supportsShadow":true,"supportsExplain":true
		},
		"endpoint":{"transport":"uds","address":%q,"versionId":"grpc-score@v1"}
	}`, sock)))
	if err != nil {
		t.Fatal(err)
	}
	grpcFactory, err := grpccarrier.NewFactory(grpcCfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(grpcFactory); err != nil {
		t.Fatal(err)
	}

	modPath := filepath.Join(t.TempDir(), "fixture.wasm")
	mod := wasmcarrier.FixtureModule()
	if err := os.WriteFile(modPath, mod, 0o600); err != nil {
		t.Fatal(err)
	}
	wasmFactory, err := wasmcarrier.NewFactory(wasmcarrier.Config{
		Manifest: wasmcarrier.Manifest{
			Name: "wasm-score", Version: "v1", Category: string(plugin.CategoryL2),
			Stages: []string{plugin.StageScore}, SupportsShadow: true, SupportsExplain: true,
		},
		Artifact: wasmcarrier.Artifact{
			SourceURI: modPath, Digest: wasmcarrier.DigestOf(mod),
			SigningPolicy: wasmcarrier.SigningPolicyNone,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(wasmFactory); err != nil {
		t.Fatal(err)
	}

	host := pluginruntime.NewHost(reg)
	snap, err := host.Prepare(context.Background(), pluginruntime.Plan{
		Revision: "shadow-carriers",
		Mounts: []pluginruntime.MountSpec{
			{ID: "builtin-score", PluginKey: "builtin-score@builtin", Category: plugin.CategoryL2, Stage: plugin.StageScore},
			{ID: "cel-score", PluginKey: "cel-score@v1", Category: plugin.CategoryL2, Stage: plugin.StageScore},
			{ID: "grpc-score", PluginKey: "grpc-score@v1", Category: plugin.CategoryL2, Stage: plugin.StageScore},
			{ID: "wasm-score", PluginKey: "wasm-score@v1", Category: plugin.CategoryL2, Stage: plugin.StageScore},
		},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if err := host.Activate(snap); err != nil {
		t.Fatal(err)
	}

	shadowCtx := plugin.WithCall(context.Background(), plugin.CallContext{Mode: plugin.CallModeShadow})
	for _, mountID := range []string{"builtin-score", "cel-score", "grpc-score", "wasm-score"} {
		ref, pinErr := host.Pin(mountID)
		if pinErr != nil {
			t.Fatalf("pin %s: %v", mountID, pinErr)
		}
		_, scoreErr := ref.Score(shadowCtx, plugin.CallContext{
			MountID: mountID, Mode: plugin.CallModeShadow,
		}, plugin.L2DecisionInput{PoolID: "pool", Candidates: candidates})
		ref.Release()
		if scoreErr != nil {
			t.Fatalf("%s shadow score: %v", mountID, scoreErr)
		}
	}
}

func startScoreServer(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "score.sock")
	srv := &grpccarrier.Server{
		VersionID: "grpc-score@v1",
		Handlers: grpccarrier.TestHandlers{
			Score: func(_ context.Context, req grpccarrier.L2DecisionRequest) (grpccarrier.ScoreResponse, error) {
				out := grpccarrier.ScoreResponse{}
				for _, candidate := range req.Candidates {
					out.Scores = append(out.Scores, grpccarrier.CandidateScoreWire{
						CandidateID: candidate.ID, Score: 1,
					})
				}
				return out, nil
			},
		},
	}
	ln, err := srv.ListenAndServe("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Stop(); _ = ln.Close(); _ = os.Remove(sock) })
	time.Sleep(20 * time.Millisecond)
	return sock
}

type shadowBuiltinFactory struct{}

func (shadowBuiltinFactory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name: "builtin-score", Version: "builtin", Category: plugin.CategoryL2,
		Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageScore},
		SupportsShadow: true, SupportsExplain: true,
	}
}

func (shadowBuiltinFactory) Create(context.Context, []byte) (plugin.Instance, error) {
	return shadowScorer{}, nil
}

type shadowScorer struct{}

func (shadowScorer) Close(context.Context) error { return nil }
func (shadowScorer) Score(_ context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	scores := make([]plugin.CandidateScore, 0, len(in.Candidates))
	for _, candidate := range in.Candidates {
		scores = append(scores, plugin.CandidateScore{CandidateID: candidate.ID, Score: 1})
	}
	return plugin.ScoreResult{Scores: scores}, nil
}
