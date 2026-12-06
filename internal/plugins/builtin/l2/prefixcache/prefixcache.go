// Package prefixcache scores approximate prefix affinity.
// Approximate prefix hits are never treated as real KV block hits.
package prefixcache

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/signalutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers prefix-cache@builtin.
type Factory struct {
	Signals signalutil.Reader
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "prefix-cache",
		Version:  "builtin",
		Category: plugin.CategoryL2,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageScore},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"modelVersion":{"type":"string"},
				"cacheDomain":{"type":"string"},
				"missingPolicy":{"type":"string","enum":["omit","reject"]}
			},
			"additionalProperties":false
		}`,
	}
}

type config struct {
	ModelVersion  string `json:"modelVersion"`
	CacheDomain   string `json:"cacheDomain"`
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
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid prefix-cache config", err)
		}
	}
	if cfg.MissingPolicy == "" {
		cfg.MissingPolicy = "omit"
	}
	return &instance{cfg: cfg, signals: f.Signals}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Score uses approximate prefix hit ratio. Domain/version mismatches omit the score.
func (i *instance) Score(_ context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	out := make([]plugin.CandidateScore, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		if i.cfg.ModelVersion != "" && c.Attrs["model_version"] != "" && c.Attrs["model_version"] != i.cfg.ModelVersion {
			continue
		}
		if i.cfg.CacheDomain != "" && c.Attrs["cache_domain"] != "" && c.Attrs["cache_domain"] != i.cfg.CacheDomain {
			continue
		}
		score, ok := i.approx(c)
		if !ok {
			if i.cfg.MissingPolicy == "reject" {
				return plugin.ScoreResult{}, plugin.NewError(plugin.KindInvalidOutput, "missing_signal", "missing prefix signal for "+c.ID)
			}
			continue
		}
		if err := signalutil.ValidateScore(score); err != nil {
			return plugin.ScoreResult{}, err
		}
		out = append(out, plugin.CandidateScore{CandidateID: c.ID, Score: score})
	}
	return plugin.ScoreResult{Scores: out}, nil
}

func (i *instance) approx(c plugin.Candidate) (float64, bool) {
	if i.signals != nil {
		if sig, ok := i.signals.LookupAnySource(c.ID, c.Generation, signals.SignalPrefixApproxHit); ok {
			return signalutil.Clamp01(sig.Value), true
		}
		// Real KV hits are a different namespace and must not be reused here.
		if _, ok := i.signals.LookupAnySource(c.ID, c.Generation, signals.SignalKVBlockHit); ok {
			return 0, false
		}
	}
	if v, ok := signalutil.AttrFloat(c.Attrs, "prefix_approx_hit"); ok {
		return signalutil.Clamp01(v), true
	}
	return 0, false
}

var _ plugin.Factory = Factory{}
var _ plugin.L2Scorer = (*instance)(nil)
