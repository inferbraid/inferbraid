// Package leastlatency scores endpoints by fresh latency samples.
//
// CEL/signal gap note: the shared signals package currently has no canonical
// latency name. This plugin defaults to looking up "inferbraid.load.latency_ms"
// via LookupAnySource and falls back to candidate attr "latency_ms" for fixtures.
package leastlatency

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/signalutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// DefaultSignalName is used until P-05 standardizes a latency signal.
const DefaultSignalName = "inferbraid.load.latency_ms"

// Factory registers least-latency@builtin.
type Factory struct {
	Signals signalutil.Reader
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "least-latency",
		Version:  "builtin",
		Category: plugin.CategoryL2,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageScore},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"signalName":{"type":"string"},
				"maxLatencyMs":{"type":"number","minimum":1},
				"missingPolicy":{"type":"string","enum":["omit","reject"]}
			},
			"additionalProperties":false
		}`,
	}
}

type config struct {
	SignalName    string  `json:"signalName"`
	MaxLatencyMs  float64 `json:"maxLatencyMs"`
	MissingPolicy string  `json:"missingPolicy"`
}

type instance struct {
	cfg     config
	signals signalutil.Reader
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{SignalName: DefaultSignalName, MaxLatencyMs: 1000, MissingPolicy: "omit"}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid least-latency config", err)
		}
	}
	if cfg.SignalName == "" {
		cfg.SignalName = DefaultSignalName
	}
	if cfg.MaxLatencyMs <= 0 {
		cfg.MaxLatencyMs = 1000
	}
	if cfg.MissingPolicy == "" {
		cfg.MissingPolicy = "omit"
	}
	return &instance{cfg: cfg, signals: f.Signals}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Score maps lower latency to higher scores. Expired/missing samples are omitted.
func (i *instance) Score(_ context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	out := make([]plugin.CandidateScore, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		latency, ok := i.latency(c)
		if !ok {
			if i.cfg.MissingPolicy == "reject" {
				return plugin.ScoreResult{}, plugin.NewError(plugin.KindInvalidOutput, "missing_signal", "missing latency for "+c.ID)
			}
			continue
		}
		score := 1 - signalutil.Clamp01(latency/i.cfg.MaxLatencyMs)
		if err := signalutil.ValidateScore(score); err != nil {
			return plugin.ScoreResult{}, err
		}
		out = append(out, plugin.CandidateScore{CandidateID: c.ID, Score: score})
	}
	return plugin.ScoreResult{Scores: out}, nil
}

func (i *instance) latency(c plugin.Candidate) (float64, bool) {
	if i.signals != nil {
		if sig, ok := i.signals.LookupAnySource(c.ID, c.Generation, i.cfg.SignalName); ok {
			return sig.Value, true
		}
	}
	return signalutil.AttrFloat(c.Attrs, "latency_ms")
}

var _ plugin.Factory = Factory{}
var _ plugin.L2Scorer = (*instance)(nil)
