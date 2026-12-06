// Package weighted implements the builtin weighted L1 selector.
package weighted

import (
	"bytes"
	"context"
	"encoding/json"
	"hash/fnv"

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

type config struct {
	Weights map[string]int `json:"weights"`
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
		weight int
	}
	var items []item
	total := 0
	for _, c := range in.Candidates {
		w := i.cfg.Weights[c.ID]
		if w == 0 {
			// weight 0 is failover-only and excluded from regular selection
			continue
		}
		items = append(items, item{id: c.ID, weight: w})
		total += w
	}
	if total == 0 || len(items) == 0 {
		return plugin.SelectResult{}, plugin.NewError(plugin.KindNoCapacity, "no_candidate", "no weighted candidate available")
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(callSeed(ctx, in)))
	n := int(h.Sum32() % uint32(total))
	for _, it := range items {
		if n < it.weight {
			return plugin.SelectResult{CandidateID: it.id}, nil
		}
		n -= it.weight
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
