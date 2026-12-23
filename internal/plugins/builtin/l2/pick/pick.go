// Package pick implements the builtin L2 final selector.
// Default modes are Top-K weighted random or Power-of-Two Choices with a local
// in-flight penalty. Explicit mode selects the deterministic highest score.
package pick

import (
	"bytes"
	"context"
	"encoding/json"
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/signalutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers pick@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "pick",
		Version:  "builtin",
		Category: plugin.CategoryL2,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StagePick},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"mode":{"type":"string","enum":["topk-weighted","p2c","highest"]},
				"topK":{"type":"integer","minimum":1},
				"inflightPenalty":{"type":"number","minimum":0,"maximum":1},
				"scores":{"type":"object"}
			},
			"additionalProperties":false
		}`,
	}
}

type config struct {
	Mode            string             `json:"mode"`
	TopK            int                `json:"topK"`
	InflightPenalty float64            `json:"inflightPenalty"`
	Scores          map[string]float64 `json:"scores"`
}

type scored struct {
	id    string
	score float64
}

type instance struct {
	cfg      config
	mu       sync.Mutex
	inflight map[string]int
}

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{Mode: "topk-weighted", TopK: 2, InflightPenalty: 0.05}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid pick config", err)
		}
	}
	if cfg.Mode == "" {
		cfg.Mode = "topk-weighted"
	}
	switch cfg.Mode {
	case "topk-weighted", "p2c", "highest":
	default:
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "unsupported pick mode")
	}
	if cfg.TopK <= 0 {
		cfg.TopK = 2
	}
	for id, score := range cfg.Scores {
		if err := signalutil.ValidateScore(score); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "score_out_of_range", "config score for "+id, err)
		}
	}
	return &instance{cfg: cfg, inflight: make(map[string]int)}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Pick chooses one candidate. Scores are read from host-aggregated scores
// first, falling back to test config scores or candidate attr "score".
// Missing scores are skipped (not treated as 0).
//
// Explain and Shadow calls are side-effect free: they neither read nor
// advance the local in-flight penalty, so repeated diagnostics against the
// same snapshot stay stable and cannot disturb live traffic accounting.
func (i *instance) Pick(ctx context.Context, in plugin.L2DecisionInput) (plugin.PickResult, error) {
	readOnly := false
	if call, ok := plugin.CallFrom(ctx); ok {
		readOnly = call.Mode == plugin.CallModeExplain || call.Mode == plugin.CallModeShadow
	}
	var aggScores map[string]float64
	if len(in.AggregatedScores) > 0 {
		aggScores = make(map[string]float64, len(in.AggregatedScores))
		for _, s := range in.AggregatedScores {
			aggScores[s.CandidateID] = s.Score
		}
	}
	items := make([]scored, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		score, ok := i.scoreOf(c, aggScores)
		if !ok {
			continue
		}
		if err := signalutil.ValidateScore(score); err != nil {
			return plugin.PickResult{}, err
		}
		adjusted := score
		if !readOnly {
			i.mu.Lock()
			n := i.inflight[c.ID]
			i.mu.Unlock()
			if n > 0 && i.cfg.InflightPenalty > 0 {
				adjusted = signalutil.Clamp01(score - i.cfg.InflightPenalty*float64(n))
			}
		}
		items = append(items, scored{id: c.ID, score: adjusted})
	}
	if len(items) == 0 {
		return plugin.PickResult{}, plugin.NewError(plugin.KindNoCapacity, "no_candidate", "no scored candidate available")
	}

	var chosen string
	switch i.cfg.Mode {
	case "highest":
		chosen = pickHighest(items, seed(ctx, in))
	case "p2c":
		chosen = pickP2C(items, seed(ctx, in))
	default:
		chosen = pickTopK(items, i.cfg.TopK, seed(ctx, in))
	}
	if !readOnly {
		i.mu.Lock()
		i.inflight[chosen]++
		i.mu.Unlock()
	}
	return plugin.PickResult{CandidateID: chosen}, nil
}

// ReleaseInflight decrements the local optimistic penalty (tests / host cleanup).
func (i *instance) ReleaseInflight(id string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.inflight[id] > 0 {
		i.inflight[id]--
	}
}

func (i *instance) scoreOf(c plugin.Candidate, aggScores map[string]float64) (float64, bool) {
	if aggScores != nil {
		if score, ok := aggScores[c.ID]; ok {
			return score, true
		}
	}
	if i.cfg.Scores != nil {
		if score, ok := i.cfg.Scores[c.ID]; ok {
			return score, true
		}
	}
	return signalutil.AttrFloat(c.Attrs, "score")
}

func pickHighest(items []scored, seed string) string {
	best := items[0]
	for _, it := range items[1:] {
		if it.score > best.score || (it.score == best.score && tieBreak(seed, it.id, best.id)) {
			best = it
		}
	}
	return best.id
}

func pickTopK(items []scored, k int, seed string) string {
	sort.SliceStable(items, func(a, b int) bool {
		if items[a].score == items[b].score {
			return items[a].id < items[b].id
		}
		return items[a].score > items[b].score
	})
	if k > len(items) {
		k = len(items)
	}
	top := items[:k]
	total := 0.0
	weights := make([]float64, len(top))
	for i, it := range top {
		w := it.score
		if w <= 0 {
			w = 1e-6
		}
		weights[i] = w
		total += w
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(seed))
	r := float64(h.Sum32()) / float64(math.MaxUint32) * total
	for i, w := range weights {
		if r < w {
			return top[i].id
		}
		r -= w
	}
	return top[len(top)-1].id
}

func pickP2C(items []scored, seed string) string {
	if len(items) == 1 {
		return items[0].id
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(seed))
	a := int(h.Sum32()) % len(items)
	_, _ = h.Write([]byte{1})
	b := int(h.Sum32()) % len(items)
	if a == b {
		b = (b + 1) % len(items)
	}
	left, right := items[a], items[b]
	if left.score > right.score || (left.score == right.score && tieBreak(seed, left.id, right.id)) {
		return left.id
	}
	return right.id
}

func tieBreak(seed, a, b string) bool {
	h := fnv.New32a()
	_, _ = h.Write([]byte(seed))
	_, _ = h.Write([]byte(a))
	ha := h.Sum32()
	h.Reset()
	_, _ = h.Write([]byte(seed))
	_, _ = h.Write([]byte(b))
	hb := h.Sum32()
	if ha == hb {
		return a < b
	}
	return ha < hb
}

func seed(ctx context.Context, in plugin.L2DecisionInput) string {
	if call, ok := plugin.CallFrom(ctx); ok && call.RequestID != "" {
		return call.RequestID
	}
	if in.Meta.RouteKey != "" {
		return in.Meta.RouteKey
	}
	ids := make([]string, len(in.Candidates))
	for i, c := range in.Candidates {
		ids[i] = c.ID
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

var _ plugin.Factory = Factory{}
var _ plugin.L2Picker = (*instance)(nil)
