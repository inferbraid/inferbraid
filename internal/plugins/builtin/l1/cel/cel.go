// Package cel implements the builtin CEL L1 Match/Filter plugin by consuming
// the shared CEL carrier environment under internal/plugins/runtime/cel.
package cel

import (
	"bytes"
	"context"
	"encoding/json"

	celcarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/cel"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers cel@builtin for L1 Match/Filter stages.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "cel",
		Version:  "builtin",
		Category: plugin.CategoryL1,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageMatch, plugin.StageFilter},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"stage":{"type":"string","enum":["Match","Filter"]},
				"expression":{"type":"string","minLength":1}
			},
			"required":["stage","expression"],
			"additionalProperties":false
		}`,
		ContractVersion: plugin.CELEnvironmentVersion,
		CarrierVersion:  plugin.CELEnvironmentVersion,
	}
}

type config struct {
	Stage      string `json:"stage"`
	Expression string `json:"expression"`
}

type instance struct {
	inner plugin.Instance
}

// Create compiles the expression against the shared CEL environment.
func (Factory) Create(ctx context.Context, raw []byte) (plugin.Instance, error) {
	var cfg config
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid cel config", err)
		}
	}
	if cfg.Expression == "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "cel expression is required")
	}
	if cfg.Stage != plugin.StageMatch && cfg.Stage != plugin.StageFilter {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "cel stage must be Match or Filter")
	}

	// Build carrier config via JSON so we can populate the unexported manifest.
	carrierRaw, err := json.Marshal(map[string]any{
		"manifest": map[string]any{
			"name":     "cel",
			"version":  "builtin",
			"category": string(plugin.CategoryL1),
		},
		"stage":      cfg.Stage,
		"expression": cfg.Expression,
	})
	if err != nil {
		return nil, plugin.WrapError(plugin.KindInternal, "cel_config", "marshal carrier config", err)
	}
	carrierCfg, err := celcarrier.ParseConfig(carrierRaw)
	if err != nil {
		return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid cel carrier config", err)
	}
	carrier, err := celcarrier.NewFactory(carrierCfg)
	if err != nil {
		return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "cel expression rejected", err)
	}
	inner, err := carrier.Create(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &instance{inner: inner}, nil
}

func (i *instance) Close(ctx context.Context) error {
	if i.inner == nil {
		return nil
	}
	return i.inner.Close(ctx)
}

// Match delegates to the CEL carrier when configured for Match.
func (i *instance) Match(ctx context.Context, in plugin.L1DecisionInput) (plugin.MatchResult, error) {
	m, ok := i.inner.(plugin.L1Matcher)
	if !ok {
		return plugin.MatchResult{}, plugin.NewError(plugin.KindInvalidOutput, "wrong_stage", "cel instance is not a Match plugin")
	}
	return m.Match(ctx, in)
}

// Filter delegates to the CEL carrier when configured for Filter.
func (i *instance) Filter(ctx context.Context, in plugin.L1DecisionInput) (plugin.FilterResult, error) {
	f, ok := i.inner.(plugin.L1Filterer)
	if !ok {
		return plugin.FilterResult{}, plugin.NewError(plugin.KindInvalidOutput, "wrong_stage", "cel instance is not a Filter plugin")
	}
	return f.Filter(ctx, in)
}

var _ plugin.Factory = Factory{}
var _ plugin.L1Matcher = (*instance)(nil)
var _ plugin.L1Filterer = (*instance)(nil)
