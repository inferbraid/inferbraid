package perf_test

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
	grpccarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	wasmcarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/wasm"
	"github.com/inferbraid/inferbraid/internal/testutil/mockopenai"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
	"github.com/inferbraid/inferbraid/tests/perf"
)

func TestBaselineMockDirectPureProxyDefaultL1L2(t *testing.T) {
	requests, concurrency, _ := loadParams()
	agg := sharedAggregator(t)

	mock := mockopenai.New(
		mockopenai.WithInstanceID("perf-mock"),
		mockopenai.WithStreamFrames(mockopenai.StreamFrame{Content: "perf-token"}),
	)
	mockURL := startMock(t, mock)

	t.Run("mock_direct", func(t *testing.T) {
		client, dialer := newReuseClient()
		stats, marks, rss, cpu := runLoad(t, client, dialer, mockURL, "", "", requests, concurrency, true)
		if !stats.Complete(requests) {
			t.Fatalf("incomplete mock_direct samples: %+v", stats)
		}
		agg.AddBaseline(perf.BaselineFromStats(
			"mock_direct",
			"Mock only",
			fmt.Sprintf("Direct client→Mock SSE; dials=%d (reuse when dials<<N)", dialer.DialCount()),
			stats, rss, cpu, marks,
		))
	})

	t.Run("pure_proxy", func(t *testing.T) {
		store := filepath.Join(t.TempDir(), "proxy.db")
		process := startMerged(t, store, mockURL)
		t.Cleanup(func() { process.stop(t) })
		client, dialer := newReuseClient()
		stats, marks, rss, cpu := runLoad(t, client, dialer, process.dataURL, "", "", requests, concurrency, true)
		if !stats.Complete(requests) {
			t.Fatalf("incomplete pure_proxy samples: %+v", stats)
		}
		agg.AddBaseline(perf.BaselineFromStats(
			"pure_proxy",
			"Mock + demo --upstream proxy",
			fmt.Sprintf("serve Upstream demo path; dials=%d", dialer.DialCount()),
			stats, rss, cpu, marks,
		))
	})

	t.Run("default_l1_l2", func(t *testing.T) {
		poolB := mockopenai.New(mockopenai.WithInstanceID("perf-pool-b"))
		poolBURL := startMock(t, poolB)
		store := filepath.Join(t.TempDir(), "l1l2.db")
		process := startMerged(t, store, "")
		t.Cleanup(func() { process.stop(t) })
		adminClient, _ := newReuseClient()
		set := putPerfDeclarations(t, adminClient, process.admin, mockURL, poolBURL, true)
		release := publishPlan(t, adminClient, process.admin, "perf-l1l2", "", set)
		waitAdmitted(t, adminClient, process.admin, release.CandidateRevision)

		client, dialer := newReuseClient()
		stats, marks, rss, cpu := runLoad(
			t, client, dialer, process.dataURL, perfAPIKey, perfHost, requests, concurrency, true,
		)
		if !stats.Complete(requests) {
			t.Fatalf("incomplete default_l1_l2 samples: %+v", stats)
		}
		agg.AddBaseline(perf.BaselineFromStats(
			"default_l1_l2",
			"Mock + configured Core (weighted L1, multi-endpoint L2 filter)",
			fmt.Sprintf("Admin publish→admit→chat; dials=%d", dialer.DialCount()),
			stats, rss, cpu, marks,
		))
	})
}

func TestBaselineWASMAndExternalRPCScore(t *testing.T) {
	_, _, carrierIters := loadParams()
	agg := sharedAggregator(t)
	candidates := []plugin.Candidate{
		{ID: "a", Attrs: map[string]string{"weight": "1"}},
		{ID: "b", Attrs: map[string]string{"weight": "0.5"}},
	}

	t.Run("wasm_score", func(t *testing.T) {
		reg := registry.New()
		modPath := filepath.Join(t.TempDir(), "fixture.wasm")
		mod := wasmcarrier.FixtureModule()
		if err := os.WriteFile(modPath, mod, 0o600); err != nil {
			t.Fatal(err)
		}
		factory, err := wasmcarrier.NewFactory(wasmcarrier.Config{
			Manifest: wasmcarrier.Manifest{
				Name: "wasm-score", Version: "v1", Category: string(plugin.CategoryL2),
				Stages: []string{plugin.StageScore},
			},
			Artifact: wasmcarrier.Artifact{
				SourceURI: modPath, Digest: wasmcarrier.DigestOf(mod),
				SigningPolicy: wasmcarrier.SigningPolicyNone,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(factory); err != nil {
			t.Fatal(err)
		}
		row := measureScoreCarrier(t, reg, "wasm-score@v1", "wasm_score", candidates, carrierIters,
			"Carrier Score microbench (wazero fixture); not full gateway HTTP")
		agg.AddBaseline(row)
	})

	t.Run("external_rpc_score", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("UDS peer identity verification requires Linux")
		}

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

		reg := registry.New()
		cfg, err := grpccarrier.ParseFactoryConfig([]byte(fmt.Sprintf(`{
			"manifest":{
				"name":"grpc-score","version":"v1","category":"l2","stages":["Score"]
			},
			"endpoint":{"transport":"uds","address":%q,"versionId":"grpc-score@v1"}
		}`, sock)))
		if err != nil {
			t.Fatal(err)
		}
		factory, err := grpccarrier.NewFactory(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.Register(factory); err != nil {
			t.Fatal(err)
		}
		row := measureScoreCarrier(t, reg, "grpc-score@v1", "external_rpc_score", candidates, carrierIters,
			"Carrier Score microbench (gRPC/UDS); not full gateway HTTP")
		agg.AddBaseline(row)
	})
}

func measureScoreCarrier(
	t *testing.T,
	reg *registry.Registry,
	pluginKey, scenarioID string,
	candidates []plugin.Candidate,
	iters int,
	notes string,
) perf.BaselineRow {
	t.Helper()
	host := pluginruntime.NewHost(reg)
	snap, err := host.Prepare(context.Background(), pluginruntime.Plan{
		Revision: "perf-carrier",
		Mounts: []pluginruntime.MountSpec{
			{ID: scenarioID, PluginKey: pluginKey, Category: plugin.CategoryL2, Stage: plugin.StageScore},
		},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if err := host.Activate(snap); err != nil {
		t.Fatal(err)
	}

	marks := &perf.Watermarks{}
	sampler := perf.StartSampler(10 * time.Millisecond)
	samples := make([]perf.LatencySample, iters)
	start := time.Now()
	for i := range iters {
		marks.Enter()
		begin := time.Now()
		ref, pinErr := host.Pin(scenarioID)
		if pinErr != nil {
			samples[i] = perf.LatencySample{Err: pinErr}
			marks.Leave()
			continue
		}
		_, scoreErr := ref.Score(context.Background(), plugin.CallContext{
			MountID: scenarioID, Mode: plugin.CallModeLive,
		}, plugin.L2DecisionInput{PoolID: "pool", Candidates: candidates})
		ref.Release()
		elapsed := time.Since(begin)
		samples[i] = perf.LatencySample{Total: elapsed, Err: scoreErr}
		marks.Leave()
	}
	stats := perf.Summarize(samples, time.Since(start))
	rss, cpu := sampler.Stop()
	stats.External = sampler.External()
	if !stats.Complete(iters) {
		t.Fatalf("%s incomplete: %+v", scenarioID, stats)
	}
	return perf.BaselineFromStats(scenarioID, "Carrier microbench / Mock fixtures", notes, stats, rss, cpu, marks)
}
