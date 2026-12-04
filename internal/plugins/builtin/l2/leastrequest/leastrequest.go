// Package leastrequest implements least-request L2 filter and scorer.
package leastrequest

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/signalutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers least-request@builtin.
type Factory struct {
	Signals signalutil.Reader
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "least-request",
		Version:  "builtin",
		Category: plugin.CategoryL2,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageFilter, plugin.StageScore},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"mode":{"type":"string","enum":["filter","score"]},
				"maxWaitingRequests":{"type":"number","minimum":0},
				"maxRunningRequests":{"type":"number","minimum":0},
				"missingPolicy":{"type":"string","enum":["omit","reject"]}
			},
			"additionalProperties":false
		}`,
	}
}

type config struct {
	Mode               string  `json:"mode"`
	MaxWaitingRequests float64 `json:"maxWaitingRequests"`
	MaxRunningRequests float64 `json:"maxRunningRequests"`
	MissingPolicy      string  `json:"missingPolicy"`
}

type instance struct {
	cfg     config
	signals signalutil.Reader
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{Mode: "score", MaxWaitingRequests: 10, MissingPolicy: "omit"}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid least-request config", err)
		}
	}
	if cfg.Mode == "" {
		cfg.Mode = "score"
	}
	if cfg.MissingPolicy == "" {
		cfg.MissingPolicy = "omit"
	}
	if cfg.Mode != "filter" && cfg.Mode != "score" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "least-request mode must be filter or score")
	}
	return &instance{cfg: cfg, signals: f.Signals}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Filter removes candidates exceeding waiting/running thresholds.
func (i *instance) Filter(_ context.Context, in plugin.L2DecisionInput) (plugin.FilterResult, error) {
	ids := make([]string, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		waiting, running, ok := i.load(c)
		if !ok {
			if i.cfg.MissingPolicy == "reject" {
				continue
			}
			ids = append(ids, c.ID)
			continue
		}
		if i.cfg.MaxWaitingRequests > 0 && waiting > i.cfg.MaxWaitingRequests {
			continue
		}
		if i.cfg.MaxRunningRequests > 0 && running > i.cfg.MaxRunningRequests {
			continue
		}
		ids = append(ids, c.ID)
	}
	return plugin.FilterResult{CandidateIDs: ids}, nil
}

// Score returns higher scores for lower in-flight load. Missing samples are
// omitted (not scored as zero) unless missingPolicy=reject.
func (i *instance) Score(_ context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	out := make([]plugin.CandidateScore, 0, len(in.Candidates))
	denom := i.cfg.MaxWaitingRequests + i.cfg.MaxRunningRequests
	if denom <= 0 {
		denom = 10
	}
	for _, c := range in.Candidates {
		waiting, running, ok := i.load(c)
		if !ok {
			if i.cfg.MissingPolicy == "reject" {
				return plugin.ScoreResult{}, plugin.NewError(plugin.KindInvalidOutput, "missing_signal", "missing load signal for "+c.ID)
			}
			continue
		}
		load := waiting + running
		score := 1 - signalutil.Clamp01(load/denom)
		if err := signalutil.ValidateScore(score); err != nil {
			return plugin.ScoreResult{}, err
		}
		out = append(out, plugin.CandidateScore{CandidateID: c.ID, Score: score})
	}
	return plugin.ScoreResult{Scores: out}, nil
}

func (i *instance) load(c plugin.Candidate) (waiting, running float64, ok bool) {
	if i.signals != nil {
		w, wok := i.signals.LookupAnySource(c.ID, c.Generation, signals.SignalLoadWaitingRequests)
		r, rok := i.signals.LookupAnySource(c.ID, c.Generation, signals.SignalLoadRunningRequests)
		if wok || rok {
			if wok {
				waiting = w.Value
			}
			if rok {
				running = r.Value
			}
			return waiting, running, true
		}
	}
	if v, found := signalutil.AttrFloat(c.Attrs, "waiting_requests"); found {
		waiting = v
		ok = true
	}
	if v, found := signalutil.AttrFloat(c.Attrs, "running_requests"); found {
		running = v
		ok = true
	}
	return waiting, running, ok
}

var (
	_ plugin.Factory    = Factory{}
	_ plugin.L2Filterer = (*instance)(nil)
	_ plugin.L2Scorer   = (*instance)(nil)
)
