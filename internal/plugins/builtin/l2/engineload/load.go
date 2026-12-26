// Package engineload scores fresh, pool-local engine metrics.
package engineload

import (
	"context"
	"encoding/json"
	"math"

	"github.com/inferbraid/inferbraid/internal/backendpool"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers the bounded engine-load scorer.
type Factory struct{}

func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{Name: "engine-load", Version: "builtin", Category: plugin.CategoryL2, Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageScore}, ConfigSchema: `{"type":"object","properties":{"metric":{"type":"string","enum":["queue","kv_usage","prefix_ratio","gpu_percent"]}},"required":["metric"],"additionalProperties":false}`}
}

type instance struct{ metric string }
type storeKey struct{}

// WithStore attaches only the current snapshot's pool view to the local call.
func WithStore(ctx context.Context, store *signals.Store) context.Context {
	return context.WithValue(ctx, storeKey{}, store)
}

func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	var cfg map[string]string
	names := map[string]string{"gpu_percent": common.SignalGPUUtilization, "queue": common.SignalLoadWaitingRequests, "kv_usage": common.SignalLoadGPUCacheUsage, "prefix_ratio": common.SignalPrefixApproxHit}
	if json.Unmarshal(raw, &cfg) != nil || len(cfg) != 1 || names[cfg["metric"]] == "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "expected queue, gpu_percent, kv_usage or prefix_ratio")
	}
	return &instance{metric: names[cfg["metric"]]}, nil
}
func (*instance) Close(context.Context) error { return nil }

// Score abstains for the whole stage if any candidate lacks comparable data.
func (i *instance) Score(ctx context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	store, _ := ctx.Value(storeKey{}).(*signals.Store)
	if store == nil {
		return plugin.ScoreResult{}, nil
	}
	if len(in.Candidates) > backendpool.MaxEngineEndpoints {
		return plugin.ScoreResult{}, nil
	}
	values, evidence, err := store.EngineValues(ctx, in.Candidates, i.metric)
	if trace, r := attribution.Invocation(ctx); trace != nil && err == nil {
		call, _ := plugin.CallFrom(ctx)
		r.MountID, r.Stage, r.PoolID = call.MountID, plugin.StageScore, in.PoolID
		r.Phase, r.Result = "engine_lookup", evidence.Result
		r.EndpointID, r.EndpointGeneration = evidence.EndpointID, evidence.Generation
		r.SignalName, r.SignalSource = i.metric, evidence.Source
		r.SignalAgeKnown = evidence.AgeKnown
		if evidence.AgeKnown {
			r.SignalAgeMillis = evidence.Age.Milliseconds()
		}
		trace.Publish(r)
	}
	if err != nil || values == nil {
		return plugin.ScoreResult{}, err
	}
	scores := make([]plugin.CandidateScore, 0, len(in.Candidates))
	for index, c := range in.Candidates {
		v := values[index]
		if i.metric == common.SignalGPUUtilization {
			v /= 100
		}
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || (i.metric != common.SignalLoadWaitingRequests && v > 1) {
			return plugin.ScoreResult{}, nil
		}
		switch i.metric {
		case common.SignalLoadWaitingRequests:
			v = 1 / (1 + v)
		case common.SignalLoadGPUCacheUsage, common.SignalGPUUtilization:
			v = 1 - v
		}
		scores = append(scores, plugin.CandidateScore{CandidateID: c.ID, Score: v})
	}
	return plugin.ScoreResult{Scores: scores}, nil
}
