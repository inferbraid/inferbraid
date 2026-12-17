// Package weighted implements the builtin weighted L1 selector.
package weighted

import (
	"bytes"
	"context"
	"encoding/json"
	"hash/fnv"
	"math"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers weighted@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "weighted",
		Version:  "builtin",
		Category: plugin.CategoryL1,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageSelect},
		ConfigSchema: `{
			"type":"object",
			"properties":{"weights":{"type":"object"}},
			"required":["weights"],
			"additionalProperties":false
		}`,
	}
}

// Weights are int64 so the cumulative total cannot overflow at 32-bit pool
// counts, even though each authorized declaration is bounded to int32.
type config struct {
	Weights map[string]int64 `json:"weights"`
}

type instance struct {
	cfg config
}

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	var cfg config
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid weighted config", err)
		}
	}
	if len(cfg.Weights) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "weighted weights must not be empty")
	}
	for candidate, weight := range cfg.Weights {
		if candidate == "" || weight < 0 {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "weighted candidates must be named and weights non-negative")
		}
	}
	return &instance{cfg: cfg}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Select implements plugin.L1Selector.
func (i *instance) Select(ctx context.Context, in plugin.L1DecisionInput) (plugin.SelectResult, error) {
	type item struct {
		id     string
		weight int64
	}
	var items []item
	var total int64
	for _, c := range in.Candidates {
		w := i.cfg.Weights[c.ID]
		if w == 0 {
			// weight 0 is failover-only and excluded from regular selection
			continue
		}
		if w < 0 {
			return plugin.SelectResult{}, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "weight must not be negative")
		}
		if total > math.MaxInt64-w {
			return plugin.SelectResult{}, plugin.NewError(plugin.KindInvalidOutput, "weight_overflow", "total weight exceeds int64 range")
		}
		items = append(items, item{id: c.ID, weight: w})
		total += w
	}
	if total == 0 || len(items) == 0 {
		return plugin.SelectResult{}, plugin.NewError(plugin.KindNoCapacity, "no_candidate", "no weighted candidate available")
	}
	// A 64-bit hash keeps the sampling space wide enough for cumulative
	// weights beyond 2^32, so late pools remain reachable. The hash value is
	// derived from the stable request id, preserving deterministic selection.
	h := fnv.New64a()
	_, _ = h.Write([]byte(callSeed(ctx, in)))
	n := h.Sum64() % uint64(total)
	for _, it := range items {
		if n < uint64(it.weight) { //nolint:gosec // weight validated non-negative above
			return plugin.SelectResult{CandidateID: it.id}, nil
		}
		n -= uint64(it.weight) //nolint:gosec // weight validated non-negative above
	}
	return plugin.SelectResult{CandidateID: items[len(items)-1].id}, nil
}

func callSeed(ctx context.Context, in plugin.L1DecisionInput) string {
	if call, ok := plugin.CallFrom(ctx); ok && call.RequestID != "" {
		return call.RequestID
	}
	return in.Meta.RouteKey
}

var _ plugin.Factory = Factory{}
var _ plugin.L1Selector = (*instance)(nil)
