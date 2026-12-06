// Package gpuusage scores endpoints by GPU cache usage (lower usage = higher score).
package gpuusage

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/signalutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers gpu-usage@builtin.
type Factory struct {
	Signals signalutil.Reader
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "gpu-usage",
		Version:  "builtin",
		Category: plugin.CategoryL2,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageScore},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"missingPolicy":{"type":"string","enum":["omit","reject"]}
			},
			"additionalProperties":false
		}`,
	}
}

type config struct {
	MissingPolicy string `json:"missingPolicy"`
}

type instance struct {
	cfg     config
	signals signalutil.Reader
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{MissingPolicy: "omit"}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid gpu-usage config", err)
		}
	}
	if cfg.MissingPolicy == "" {
		cfg.MissingPolicy = "omit"
	}
	return &instance{cfg: cfg, signals: f.Signals}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Score returns 1-usage for fresh samples; missing/expired samples are omitted.
func (i *instance) Score(_ context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	out := make([]plugin.CandidateScore, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		usage, ok := i.usage(c)
		if !ok {
			if i.cfg.MissingPolicy == "reject" {
				return plugin.ScoreResult{}, plugin.NewError(plugin.KindInvalidOutput, "missing_signal", "missing gpu usage for "+c.ID)
			}
			continue
		}
		score := 1 - signalutil.Clamp01(usage)
		if err := signalutil.ValidateScore(score); err != nil {
			return plugin.ScoreResult{}, err
		}
		out = append(out, plugin.CandidateScore{CandidateID: c.ID, Score: score})
	}
	return plugin.ScoreResult{Scores: out}, nil
}

func (i *instance) usage(c plugin.Candidate) (float64, bool) {
	if i.signals != nil {
		if sig, ok := i.signals.LookupAnySource(c.ID, c.Generation, signals.SignalLoadGPUCacheUsage); ok {
			return sig.Value, true
		}
	}
	return signalutil.AttrFloat(c.Attrs, "gpu_cache_usage")
}

var _ plugin.Factory = Factory{}
var _ plugin.L2Scorer = (*instance)(nil)
