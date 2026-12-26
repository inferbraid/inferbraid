package full_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"google.golang.org/grpc"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/leastrequest"
	grpccarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	"github.com/inferbraid/inferbraid/internal/plugins/scorecheck"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type benchmarkScorer struct {
	*testScorer
	scorer plugin.L2Scorer
}

func (s benchmarkScorer) Score(ctx context.Context, req *pluginv1.L2DecisionRequest) (*pluginv1.ScoreResponse, error) {
	in := plugin.L2DecisionInput{PoolID: req.GetPoolId()}
	for _, c := range req.GetCandidates() {
		in.Candidates = append(in.Candidates, plugin.Candidate{ID: c.GetId(), Generation: c.GetGeneration(), Attrs: c.GetAttrs()})
	}
	result, err := s.scorer.Score(ctx, in)
	if err != nil {
		return nil, err
	}
	out := &pluginv1.ScoreResponse{}
	for _, v := range result.Scores {
		out.Scores = append(out.Scores, &pluginv1.CandidateScore{CandidateId: v.CandidateID, Score: v.Score})
	}
	return out, nil
}

// BenchmarkScoreCarrier measures Score plus host validation, including both
// sides of the in-process UDS round trip. It excludes HTTP and inference.
func BenchmarkScoreCarrier(b *testing.B) {
	ctx := plugin.WithCall(b.Context(), plugin.CallContext{Mode: plugin.CallModeLive, RequestID: "bench"})
	builtin, err := (leastrequest.Factory{}).Create(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = builtin.Close(context.Background()) })
	server := benchmarkScorer{&testScorer{}, builtin.(plugin.L2Scorer)}
	socket := filepath.Join(b.TempDir(), "score.sock")
	serveProtoPlugin(b, socket, func(g *grpc.Server) {
		pluginv1.RegisterPluginInfoServer(g, server)
		pluginv1.RegisterL2Server(g, server)
	})
	factory, err := grpccarrier.NewProtobufFactory(plugin.Manifest{
		Name: "demo-score", Version: "v1", ImplementationID: "example/scorer/1", Category: plugin.CategoryL2, Stages: []string{plugin.StageScore},
	}, socket, uint32(os.Geteuid())) //nolint:gosec // Linux process euid is non-negative.
	if err != nil {
		b.Fatal(err)
	}
	external, err := factory.Create(ctx, []byte(`{"endpoint":"preferred"}`))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = external.Close(context.Background()) })
	in := plugin.L2DecisionInput{PoolID: "pool", Candidates: []plugin.Candidate{
		{ID: "first", Attrs: map[string]string{"waiting_requests": "10"}},
		{ID: "preferred", Attrs: map[string]string{"waiting_requests": "0"}},
	}}
	want := []plugin.CandidateScore{{CandidateID: "first", Score: 0}, {CandidateID: "preferred", Score: 1}}
	for _, tc := range []struct {
		name   string
		scorer plugin.L2Scorer
	}{
		{"builtin", server.scorer}, {"protobuf_uds", external.(plugin.L2Scorer)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				result, err := tc.scorer.Score(ctx, in)
				if err != nil {
					b.Fatal(err)
				}
				if err := scorecheck.Validate(in.Candidates, result.Scores); err != nil {
					b.Fatal(err)
				}
				if !slices.Equal(result.Scores, want) {
					b.Fatalf("scores=%v", result.Scores)
				}
			}
		})
	}
}
