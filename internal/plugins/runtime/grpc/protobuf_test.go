package grpccarrier

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestProtobufRoutingMetadataExcludesAdapterExtensions(t *testing.T) {
	t.Parallel()
	estimate := int64(32)
	projected := protobufMeta(meta.RequestMeta{
		OperationID: "openai.chat", RouteKey: "chat", ResponseMode: "stream",
		RequiredCaps: []string{"sse"}, EstimatedIn: &estimate,
		ExplicitBudget: map[string]int64{"maxTokens": 64},
		Extensions: map[string]any{
			"routeKey": "must-not-override-the-route",
			"cacheKey": "local-adapter-only",
			"session":  map[string]string{"opaque": "not-exported"},
		},
	})
	want := &pluginv1.RequestMeta{
		OperationId: "openai.chat", RouteKey: "chat", ResponseMode: "stream",
		RequiredCapabilities: []string{"sse"}, EstimatedInputTokens: &estimate,
		ExplicitBudget: map[string]int64{"maxTokens": 64},
	}
	if !proto.Equal(projected, want) {
		t.Fatalf("wire metadata = %v, want the v1 routing allowlist %v", projected, want)
	}
}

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
		ContractVersion:  capabilities.GRPCContract,
		CarrierVersion:   capabilities.GRPCContract,
	}, nil
}

func (fakeProtoPickerServer) ValidateConfig(context.Context, *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}

func (s fakeProtoPickerServer) Pick(_ context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error) {
	return s.onPick(req)
}

func startFakeProtoPicker(t *testing.T, onPick func(*pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error)) plugin.L2Picker {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("UDS peer identity verification requires Linux")
	}
	socket := filepath.Join(t.TempDir(), "pick.sock")
	var lc net.ListenConfig
	lis, err := lc.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	impl := fakeProtoPickerServer{onPick: onPick}
	pluginv1.RegisterPluginInfoServer(srv, impl)
	pluginv1.RegisterL2Server(srv, impl)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})

	factory, err := NewProtobufFactory(plugin.Manifest{
		Name:             "demo-pick",
		Version:          "v1",
		ImplementationID: "test/demo-pick/1",
		Category:         plugin.CategoryL2,
		Stages:           []string{plugin.StagePick},
	}, socket, uint32(os.Geteuid())) //nolint:gosec // current process euid is non-negative on Linux
	if err != nil {
		t.Fatalf("NewProtobufFactory failed: %v", err)
	}
	inst, err := factory.Create(t.Context(), []byte(`{}`))
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })
	return inst.(plugin.L2Picker)
}

func TestProtobufL2PickPassesAggregatedScoresAndPlan(t *testing.T) {
	t.Parallel()
	var gotScores []*pluginv1.CandidateScore
	planPayload := []byte(`{"schemaVersion":"prefill-decode/v1","poolId":"pool-a"}`)
	picker := startFakeProtoPicker(t, func(req *pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error) {
		gotScores = req.GetAggregatedScores()
		return &pluginv1.PickResponse{
			CandidateId:   "prefill-1",
			PlanType:      "prefill-decode/v1",
			PlanVersion:   "prefill-decode/v1",
			ExecutionPlan: planPayload,
		}, nil
	})

	res, err := picker.Pick(t.Context(), plugin.L2DecisionInput{
		PoolID: "pool-a",
		Candidates: []plugin.Candidate{
			{ID: "prefill-1", Generation: "g1", Attrs: map[string]string{"role": "prefill"}},
			{ID: "decode-1", Generation: "g2", Attrs: map[string]string{"role": "decode"}},
		},
		AggregatedScores: []plugin.CandidateScore{
			{CandidateID: "prefill-1", Score: 0.9},
			{CandidateID: "decode-1", Score: 0.75},
		},
	})
	if err != nil {
		t.Fatalf("Pick failed: %v", err)
	}
	if len(gotScores) != 2 || gotScores[0].GetCandidateId() != "prefill-1" || gotScores[0].GetScore() != 0.9 {
		t.Fatalf("received aggregated_scores = %#v", gotScores)
	}
	if res.CandidateID != "prefill-1" || res.PlanType != "prefill-decode/v1" || res.PlanVersion != "prefill-decode/v1" {
		t.Fatalf("unexpected PickResult: %#v", res)
	}
	if !bytes.Equal(res.ExecutionPlan, planPayload) {
		t.Fatalf("executionPlan = %q, want %q", res.ExecutionPlan, planPayload)
	}
}

func TestProtobufL2PickRejectsInvalidOutputs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		resp *pluginv1.PickResponse
	}{
		{name: "empty candidate", resp: &pluginv1.PickResponse{CandidateId: ""}},
		{name: "unknown candidate", resp: &pluginv1.PickResponse{CandidateId: "foreign-ep"}},
		{name: "oversized execution plan", resp: &pluginv1.PickResponse{
			CandidateId:   "ep-1",
			PlanType:      "prefill-decode/v1",
			ExecutionPlan: bytes.Repeat([]byte("a"), maxExecutionPlanBytes+1),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			picker := startFakeProtoPicker(t, func(*pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error) {
				return tc.resp, nil
			})
			_, err := picker.Pick(t.Context(), plugin.L2DecisionInput{
				PoolID:     "pool-a",
				Candidates: []plugin.Candidate{{ID: "ep-1", Generation: "g1"}},
			})
			if err == nil {
				t.Fatalf("%s: expected Pick error", tc.name)
			}
		})
	}
}

func TestPinnedChannelSurvivesIdle(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux peer credentials required")
	}
	socket := filepath.Join(t.TempDir(), "idle.sock")
	var lc net.ListenConfig
	lis, err := lc.Listen(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	pluginv1.RegisterL2Server(srv, fakeProtoPickerServer{onPick: func(*pluginv1.L2DecisionRequest) (*pluginv1.PickResponse, error) {
		return &pluginv1.PickResponse{CandidateId: "verified"}, nil
	}})
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()
	// Compress the gRPC default idle period to avoid a 30-minute test.
	conn, _, err := dial(t.Context(), Endpoint{Transport: TransportUDS, Address: socket, VersionID: "demo@1", singleUse: true}, TLSConfig{}, Limits{}, grpc.WithIdleTimeout(200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	picker := pluginv1.NewL2Client(conn)
	for attempt := range 3 {
		if attempt == 1 {
			time.Sleep(time.Second)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		out, err := picker.Pick(ctx, &pluginv1.L2DecisionRequest{})
		cancel()
		if err != nil || out.GetCandidateId() != "verified" {
			t.Fatalf("pick %d: %v, %v", attempt, out, err)
		}
	}
}
