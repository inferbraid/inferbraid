package grpccarrier_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	grpccarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func startUDSServer(t *testing.T, versionID string, handlers grpccarrier.TestHandlers) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}
	sock := filepath.Join(t.TempDir(), "plugin.sock")
	srv := &grpccarrier.Server{VersionID: versionID, Handlers: handlers}
	ln, err := srv.ListenAndServe("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		srv.Stop()
		_ = ln.Close()
		_ = os.Remove(sock)
	})
	time.Sleep(20 * time.Millisecond)
	return sock
}

func TestHandshakeRejectsRemoteMissingDeclaredStage(t *testing.T) {
	t.Parallel()
	sock := startUDSServer(t, "scorer@v1", grpccarrier.TestHandlers{
		Describe: func(context.Context) (grpccarrier.DescribeResponse, error) {
			return grpccarrier.DescribeResponse{
				Name: "scorer", Version: "v1", ContractVersion: grpccarrier.CarrierContractVersion,
				Stages: []string{plugin.StageFilter},
			}, nil
		},
	})
	cfg, err := grpccarrier.ParseFactoryConfig([]byte(`{
		"manifest":{"name":"scorer","version":"v1","category":"l2","stages":["Score"]},
		"endpoint":{"transport":"uds","address":"` + sock + `","versionId":"scorer@v1"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	factory, err := grpccarrier.NewFactory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := factory.Create(context.Background(), nil); err == nil {
		t.Fatal("remote Describe missing declared stage must fail handshake")
	}
}

func TestUDSAdmitLeaseIdempotency(t *testing.T) {
	t.Parallel()
	const version = "quota@v1"
	sock := startUDSServer(t, version, grpccarrier.TestHandlers{})
	cfg, err := grpccarrier.ParseFactoryConfig([]byte(`{
		"manifest": {
			"name":"quota","version":"v1","category":"l1",
			"stages":["Admit","RenewLease","ReleaseLease","OnFinish"],
			"supportsShadow":true
		},
		"endpoint":{"transport":"uds","address":"` + sock + `","versionId":"quota@v1"},
		"limits":{"defaultDeadline":1000000000}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	factory, err := grpccarrier.NewFactory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := factory.Create(context.Background(), []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close(context.Background()) }()

	admittor := inst.(plugin.L1Admittor)
	ctx := plugin.WithCall(context.Background(), plugin.CallContext{
		PluginVersionID: version,
		RequestID:       "r1",
		Mode:            plugin.CallModeLive,
		Deadline:        time.Now().Add(time.Second),
	})
	first, err := admittor.Admit(ctx, plugin.PoolAdmitInput{
		Subject:        meta.Subject{ID: "u1"},
		PoolID:         "pool-a",
		IdempotencyKey: "idem-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Lease == nil {
		t.Fatal("expected lease")
	}
	second, err := admittor.Admit(ctx, plugin.PoolAdmitInput{
		Subject:        meta.Subject{ID: "u1"},
		PoolID:         "pool-a",
		IdempotencyKey: "idem-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.Lease == nil || second.Lease.ID != first.Lease.ID {
		t.Fatalf("idempotent admit mismatch: %+v vs %+v", first.Lease, second.Lease)
	}
}

func TestShadowRejectsSideEffectStage(t *testing.T) {
	t.Parallel()
	const version = "quota@v1"
	sock := startUDSServer(t, version, grpccarrier.TestHandlers{})
	cfg, err := grpccarrier.ParseFactoryConfig([]byte(`{
		"manifest":{"name":"quota","version":"v1","category":"l1","stages":["Admit"],"supportsShadow":true},
		"endpoint":{"transport":"uds","address":"` + sock + `","versionId":"quota@v1"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	factory, err := grpccarrier.NewFactory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := factory.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close(context.Background()) }()

	ctx := plugin.WithCall(context.Background(), plugin.CallContext{
		PluginVersionID: version,
		Mode:            plugin.CallModeShadow,
	})
	_, err = inst.(plugin.L1Admittor).Admit(ctx, plugin.PoolAdmitInput{IdempotencyKey: "x", PoolID: "p"})
	if err == nil {
		t.Fatal("shadow must reject side-effect Admit")
	}
}

func TestIllegalScoreRejected(t *testing.T) {
	t.Parallel()
	const version = "scorer@v1"
	sock := startUDSServer(t, version, grpccarrier.TestHandlers{
		Score: func(context.Context, grpccarrier.L2DecisionRequest) (grpccarrier.ScoreResponse, error) {
			return grpccarrier.ScoreResponse{Scores: []grpccarrier.CandidateScoreWire{
				{CandidateID: "evil", Score: 0.9},
			}}, nil
		},
	})
	cfg, err := grpccarrier.ParseFactoryConfig([]byte(`{
		"manifest":{"name":"scorer","version":"v1","category":"l2","stages":["Score"]},
		"endpoint":{"transport":"uds","address":"` + sock + `","versionId":"scorer@v1"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	factory, err := grpccarrier.NewFactory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := factory.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close(context.Background()) }()
	_, err = inst.(plugin.L2Scorer).Score(context.Background(), plugin.L2DecisionInput{
		Candidates: []plugin.Candidate{{ID: "a"}},
	})
	if err == nil {
		t.Fatal("expected illegal candidate rejection")
	}
}

func TestOldContractRejected(t *testing.T) {
	t.Parallel()
	const version = "legacy@v0"
	sock := startUDSServer(t, version, grpccarrier.TestHandlers{
		Describe: func(context.Context) (grpccarrier.DescribeResponse, error) {
			return grpccarrier.DescribeResponse{
				Name:            "legacy",
				Version:         "v0",
				ContractVersion: "inferbraid.plugin.v0",
			}, nil
		},
	})
	cfg, err := grpccarrier.ParseFactoryConfig([]byte(`{
		"manifest":{"name":"legacy","version":"v0","category":"l1","stages":["Admit"]},
		"endpoint":{"transport":"uds","address":"` + sock + `","versionId":"legacy@v0"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	factory, err := grpccarrier.NewFactory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, err = factory.Create(context.Background(), nil)
	if err == nil {
		t.Fatal("expected old SDK/contract rejection")
	}
}
