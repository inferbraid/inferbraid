// Package sessionsticky scores soft session affinity. Stickiness is preference
// only and never implies state ownership.
package sessionsticky

import (
	"bytes"
	"context"
	"encoding/json"
	"hash/fnv"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers session-sticky@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "session-sticky",
		Version:  "builtin",
		Category: plugin.CategoryL2,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageScore},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"sessionHeader":{"type":"string","minLength":1},
				"hitScore":{"type":"number","minimum":0,"maximum":1},
				"missScore":{"type":"number","minimum":0,"maximum":1}
			},
			"required":["sessionHeader"],
			"additionalProperties":false
		}`,
	}
}

type config struct {
	SessionHeader string  `json:"sessionHeader"`
	HitScore      float64 `json:"hitScore"`
	MissScore     float64 `json:"missScore"`
}

type instance struct {
	cfg config
}

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{HitScore: 1, MissScore: 0}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid session-sticky config", err)
		}
	}
	if strings.TrimSpace(cfg.SessionHeader) == "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "sessionHeader is required")
	}
	if cfg.HitScore < 0 || cfg.HitScore > 1 || cfg.MissScore < 0 || cfg.MissScore > 1 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "sticky scores must be in [0,1]")
	}
	return &instance{cfg: cfg}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Score prefers the endpoint hashed from the session header among candidates.
func (i *instance) Score(ctx context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	session := sessionValue(in, i.cfg.SessionHeader)
	if session == "" || len(in.Candidates) == 0 {
		// No sticky key: omit scores rather than invent affinity.
		return plugin.ScoreResult{Scores: nil}, nil
	}
	target := stickyTarget(session, in.Candidates)
	out := make([]plugin.CandidateScore, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		score := i.cfg.MissScore
		if c.ID == target {
			score = i.cfg.HitScore
		}
		out = append(out, plugin.CandidateScore{CandidateID: c.ID, Score: score})
	}
	_ = ctx
	return plugin.ScoreResult{Scores: out}, nil
}

func sessionValue(in plugin.L2DecisionInput, header string) string {
	raw, _ := in.Meta.Extensions["headers"].(map[string]string)
	if raw == nil {
		return ""
	}
	if v := raw[header]; v != "" {
		return v
	}
	for k, v := range raw {
		if strings.EqualFold(k, header) {
			return v
		}
	}
	return ""
}

func stickyTarget(session string, candidates []plugin.Candidate) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(session))
	idx := int(h.Sum32()) % len(candidates)
	// Stable order by ID for deterministic hashing across input order differences.
	ids := make([]string, len(candidates))
	for i, c := range candidates {
		ids[i] = c.ID
	}
	sortStrings(ids)
	return ids[idx%len(ids)]
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		j := i
		for j > 0 && items[j] < items[j-1] {
			items[j], items[j-1] = items[j-1], items[j]
			j--
		}
	}
}

var _ plugin.Factory = Factory{}
var _ plugin.L2Scorer = (*instance)(nil)
