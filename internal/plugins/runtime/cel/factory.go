package celcarrier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Config declares one CEL expression mount.
type Config struct {
	Manifest         Manifest          `json:"manifest"`
	Stage            string            `json:"stage"`
	Expression       string            `json:"expression"`
	HostCapabilities map[string]string `json:"hostCapabilities,omitempty"`
}

// Manifest is the CEL plugin version declaration embedded in carrier config.
type Manifest struct {
	Name                 string   `json:"name"`
	Version              string   `json:"version"`
	Category             string   `json:"category"`
	RequiredCapabilities []string `json:"requiredCapabilities,omitempty"`
	SupportsShadow       bool     `json:"supportsShadow,omitempty"`
	SupportsExplain      bool     `json:"supportsExplain,omitempty"`
}

// Factory type-checks a CEL expression at construction (CP-style) and warms
// a program for DP evaluation.
type Factory struct {
	cfg      Config
	env      *cel.Env
	program  cel.Program
	wantType *cel.Type
}

func NewFactory(cfg Config) (*Factory, error) {
	if cfg.Manifest.Name == "" || cfg.Manifest.Version == "" {
		return nil, fmt.Errorf("celcarrier: manifest name/version required")
	}
	if cfg.Expression == "" {
		return nil, fmt.Errorf("celcarrier: expression is required")
	}
	if cfg.Stage == "" {
		return nil, fmt.Errorf("celcarrier: stage is required")
	}
	category := plugin.Category(cfg.Manifest.Category)
	if !plugin.CarrierSupportsStage(plugin.RuntimeCEL, category, cfg.Stage) {
		return nil, fmt.Errorf("celcarrier: stage %q unsupported for cel/%s", cfg.Stage, category)
	}
	env, want, err := envForStage(cfg.Stage)
	if err != nil {
		return nil, err
	}
	ast, issues := env.Compile(cfg.Expression)
	if issues != nil && issues.Err() != nil {
		return nil, fmt.Errorf("celcarrier: type check: %w", issues.Err())
	}
	if !ast.OutputType().IsExactType(want) && !ast.OutputType().IsAssignableType(want) {
		// Allow dyn assignability only when exact match fails for list/bool/double.
		if !compatibleReturn(ast.OutputType(), want) {
			return nil, fmt.Errorf("celcarrier: expression returns %v, want %v", ast.OutputType(), want)
		}
	}
	program, err := env.Program(ast, cel.CostLimit(CostBudget), cel.EvalOptions(cel.OptOptimize))
	if err != nil {
		return nil, fmt.Errorf("celcarrier: program: %w", err)
	}
	return &Factory{cfg: cfg, env: env, program: program, wantType: want}, nil
}

func compatibleReturn(got, want *cel.Type) bool {
	if got.IsExactType(want) {
		return true
	}
	switch want.Kind() {
	case types.ListKind:
		return got.Kind() == types.ListKind
	case types.BoolKind:
		return got.Kind() == types.BoolKind
	case types.DoubleKind:
		return got.Kind() == types.DoubleKind || got.Kind() == types.IntKind
	default:
		return false
	}
}

func (f *Factory) Manifest() plugin.Manifest {
	m := f.cfg.Manifest
	return plugin.Manifest{
		Name:                 m.Name,
		Version:              m.Version,
		Category:             plugin.Category(m.Category),
		Runtime:              plugin.RuntimeCEL,
		Stages:               []string{f.cfg.Stage},
		RequiredCapabilities: append([]string(nil), m.RequiredCapabilities...),
		ContractVersion:      EnvironmentVersion,
		CarrierVersion:       EnvironmentVersion,
		SupportsShadow:       m.SupportsShadow,
		SupportsExplain:      m.SupportsExplain,
	}
}

func (f *Factory) Create(ctx context.Context, _ []byte) (plugin.Instance, error) {
	_ = ctx
	manifest := f.Manifest()
	if _, err := manifest.CheckCapabilities(f.cfg.HostCapabilities); err != nil {
		return nil, fmt.Errorf("celcarrier: warmup capability check: %w", err)
	}
	// DP warmup: run a cheap no-op activation to ensure the program is executable.
	switch f.cfg.Stage {
	case plugin.StageFilter:
		_, _, err := f.program.Eval(map[string]any{
			"attrs":        map[string]string{},
			"candidate":    map[string]string{"id": "warmup"},
			"candidate_id": "warmup",
		})
		if err != nil && !isMissingErr(err) && !isCELErr(err) {
			return nil, fmt.Errorf("celcarrier: warmup: %w", err)
		}
	case plugin.StageScore:
		_, _, err := f.program.Eval(map[string]any{
			"attrs":        map[string]string{},
			"candidate":    map[string]string{"id": "warmup"},
			"candidate_id": "warmup",
			"pool_id":      "warmup",
		})
		if err != nil && !isMissingErr(err) && !isCELErr(err) {
			return nil, fmt.Errorf("celcarrier: warmup: %w", err)
		}
	case plugin.StageMatch:
		_, _, err := f.program.Eval(map[string]any{
			"attrs":         map[string]string{},
			"candidate_ids": []string{},
			"route_key":     "",
		})
		if err != nil && !isMissingErr(err) && !isCELErr(err) {
			return nil, fmt.Errorf("celcarrier: warmup: %w", err)
		}
	}
	return f.wrap(&instance{factory: f, manifest: manifest}), nil
}

func isMissingErr(err error) bool {
	return err != nil && (contains(err.Error(), "no such key") || contains(err.Error(), "not found"))
}

func isCELErr(err error) bool {
	var celErr *types.Err
	return errors.As(err, &celErr)
}

func contains(s, sub string) bool {
	return sub == "" || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

type instance struct {
	factory  *Factory
	manifest plugin.Manifest
}

func (i *instance) Close(context.Context) error { return nil }

func (i *instance) Match(ctx context.Context, in plugin.L1DecisionInput) (plugin.MatchResult, error) {
	_ = ctx
	ids := make([]string, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		ids = append(ids, c.ID)
	}
	out, err := i.eval(map[string]any{
		"attrs":         cloneAttrs(in.Attrs),
		"candidate_ids": ids,
		"route_key":     in.Meta.RouteKey,
	})
	if err != nil {
		return plugin.MatchResult{}, err
	}
	list, ok := out.([]ref.Val)
	if !ok {
		if raw, ok := out.([]any); ok {
			preferred := make([]string, 0, len(raw))
			for _, v := range raw {
				s, ok := v.(string)
				if !ok {
					return plugin.MatchResult{}, plugin.NewError(plugin.KindInvalidOutput, "cel_type", "match must return list of string")
				}
				preferred = append(preferred, s)
			}
			return plugin.MatchResult{PreferredIDs: preferred}, nil
		}
		// cel-go may return a lister interface
		if lister, ok := out.(interface{ Value() any }); ok {
			if raw, ok := lister.Value().([]string); ok {
				return plugin.MatchResult{PreferredIDs: append([]string(nil), raw...)}, nil
			}
			if raw, ok := lister.Value().([]any); ok {
				preferred := make([]string, 0, len(raw))
				for _, v := range raw {
					s, ok := v.(string)
					if !ok {
						return plugin.MatchResult{}, plugin.NewError(plugin.KindInvalidOutput, "cel_type", "match must return list of string")
					}
					preferred = append(preferred, s)
				}
				return plugin.MatchResult{PreferredIDs: preferred}, nil
			}
		}
		return plugin.MatchResult{}, plugin.NewError(plugin.KindInvalidOutput, "cel_type", "match must return list of string")
	}
	_ = list
	preferred := make([]string, 0, len(list))
	for _, v := range list {
		s, ok := v.Value().(string)
		if !ok {
			return plugin.MatchResult{}, plugin.NewError(plugin.KindInvalidOutput, "cel_type", "match must return list of string")
		}
		preferred = append(preferred, s)
	}
	return plugin.MatchResult{PreferredIDs: preferred}, nil
}

func (i *instance) Filter(ctx context.Context, in plugin.L1DecisionInput) (plugin.FilterResult, error) {
	_ = ctx
	kept := make([]string, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		attrs := cloneAttrs(c.Attrs)
		if attrs == nil {
			attrs = map[string]string{}
		}
		attrs["id"] = c.ID
		out, err := i.eval(map[string]any{
			"attrs":        cloneAttrs(in.Attrs),
			"candidate":    attrs,
			"candidate_id": c.ID,
		})
		if err != nil {
			// Missing/error must not be treated as false — surface as evaluation error.
			return plugin.FilterResult{}, err
		}
		b, ok := out.(bool)
		if !ok {
			return plugin.FilterResult{}, plugin.NewError(plugin.KindInvalidOutput, "cel_type", "filter must return bool")
		}
		if b {
			kept = append(kept, c.ID)
		}
	}
	return plugin.FilterResult{CandidateIDs: kept}, nil
}

// FilterL2 adapts the same per-candidate bool expression to L2.
func (i *instance) FilterL2(ctx context.Context, in plugin.L2DecisionInput) (plugin.FilterResult, error) {
	return i.Filter(ctx, plugin.L1DecisionInput{Candidates: in.Candidates})
}

func (i *instance) Score(ctx context.Context, in plugin.L2DecisionInput) (plugin.ScoreResult, error) {
	_ = ctx
	scores := make([]plugin.CandidateScore, 0, len(in.Candidates))
	for _, c := range in.Candidates {
		attrs := cloneAttrs(c.Attrs)
		if attrs == nil {
			attrs = map[string]string{}
		}
		attrs["id"] = c.ID
		out, err := i.eval(map[string]any{
			"attrs":        map[string]string{},
			"candidate":    attrs,
			"candidate_id": c.ID,
			"pool_id":      in.PoolID,
		})
		if err != nil {
			return plugin.ScoreResult{}, err
		}
		var score float64
		switch v := out.(type) {
		case float64:
			score = v
		case int64:
			score = float64(v)
		default:
			return plugin.ScoreResult{}, plugin.NewError(plugin.KindInvalidOutput, "cel_type", "score must return double")
		}
		if math.IsNaN(score) || math.IsInf(score, 0) || score < 0 || score > 1 {
			return plugin.ScoreResult{}, plugin.NewError(plugin.KindInvalidOutput, "score_out_of_range", "score must be in [0,1]")
		}
		scores = append(scores, plugin.CandidateScore{CandidateID: c.ID, Score: score})
	}
	return plugin.ScoreResult{Scores: scores}, nil
}

func (i *instance) eval(activation map[string]any) (any, error) {
	out, details, err := i.factory.program.Eval(activation)
	if err != nil {
		return nil, plugin.WrapError(plugin.KindInternal, "cel_eval", "cel evaluation failed", err)
	}
	if details != nil && details.ActualCost() != nil && *details.ActualCost() > CostBudget {
		return nil, plugin.NewError(plugin.KindTimeout, "cel_budget", "cel cost budget exceeded")
	}
	if types.IsError(out) {
		// Explicit evaluation error — distinct from boolean false.
		return nil, plugin.NewError(plugin.KindInternal, "cel_error", out.Value().(error).Error())
	}
	if types.IsUnknown(out) {
		return nil, plugin.NewError(plugin.KindInternal, "cel_missing", "cel result is unknown/missing")
	}
	return out.Value(), nil
}

func cloneAttrs(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}

// ParseConfig decodes CEL carrier JSON.
func ParseConfig(raw []byte) (Config, error) {
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// l2FilterAdapter exposes L2 Filter without colliding with L1 Filter method set
// when both are needed; CEL mounts are single-stage so the concrete instance
// implements the matching SPI only.
type l2FilterAdapter struct{ *instance }

func (a *l2FilterAdapter) Filter(ctx context.Context, in plugin.L2DecisionInput) (plugin.FilterResult, error) {
	return a.FilterL2(ctx, in)
}

func (f *Factory) wrap(inst *instance) plugin.Instance {
	switch f.cfg.Stage {
	case plugin.StageFilter:
		if plugin.Category(f.cfg.Manifest.Category) == plugin.CategoryL2 {
			return &l2FilterAdapter{instance: inst}
		}
		return inst
	case plugin.StageScore:
		return inst
	case plugin.StageMatch:
		return inst
	default:
		return inst
	}
}

var (
	_ plugin.Factory    = (*Factory)(nil)
	_ plugin.L1Matcher  = (*instance)(nil)
	_ plugin.L1Filterer = (*instance)(nil)
	_ plugin.L2Scorer   = (*instance)(nil)
	_ plugin.L2Filterer = (*l2FilterAdapter)(nil)
)
