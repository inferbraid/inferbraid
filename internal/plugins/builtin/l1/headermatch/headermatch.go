// Package headermatch implements the builtin header-match L1 matcher.
// Trusted attrs and ordinary headers are never mixed: each rule declares its source.
package headermatch

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers header-match@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "header-match",
		Version:  "builtin",
		Category: plugin.CategoryL1,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageMatch},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"rules":{
					"type":"array",
					"items":{
						"type":"object",
						"properties":{
							"source":{"type":"string","enum":["header","attr"]},
							"name":{"type":"string","minLength":1},
							"exact":{"type":"string"},
							"prefix":{"type":"string"},
							"target":{"type":"string","minLength":1}
						},
						"required":["source","name","target"],
						"additionalProperties":false
					}
				}
			},
			"required":["rules"],
			"additionalProperties":false
		}`,
	}
}

type rule struct {
	Source string `json:"source"`
	Name   string `json:"name"`
	Exact  string `json:"exact"`
	Prefix string `json:"prefix"`
	Target string `json:"target"`
}

type config struct {
	Rules []rule `json:"rules"`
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
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid header-match config", err)
		}
	}
	if len(cfg.Rules) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "header-match rules must not be empty")
	}
	for _, r := range cfg.Rules {
		if r.Name == "" || r.Target == "" {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "header-match rule name/target required")
		}
		if r.Source != "header" && r.Source != "attr" {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "header-match source must be header or attr")
		}
		if r.Exact == "" && r.Prefix == "" {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "header-match rule needs exact or prefix")
		}
	}
	return &instance{cfg: cfg}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Match returns soft preferences for hard-constraint-satisfying candidates only.
func (i *instance) Match(_ context.Context, in plugin.L1DecisionInput) (plugin.MatchResult, error) {
	allowed := make(map[string]struct{}, len(in.Candidates))
	for _, c := range in.Candidates {
		allowed[c.ID] = struct{}{}
	}
	preferred := make([]string, 0)
	seen := make(map[string]struct{})
	for _, r := range i.cfg.Rules {
		value := lookup(r.Source, r.Name, in)
		if value == "" || !matches(value, r) {
			continue
		}
		if _, ok := allowed[r.Target]; !ok {
			// Preference outside the hard-constraint set is ignored.
			continue
		}
		if _, dup := seen[r.Target]; dup {
			continue
		}
		seen[r.Target] = struct{}{}
		preferred = append(preferred, r.Target)
	}
	return plugin.MatchResult{PreferredIDs: preferred}, nil
}

func lookup(source, name string, in plugin.L1DecisionInput) string {
	switch source {
	case "attr":
		if in.Attrs == nil {
			return ""
		}
		return in.Attrs[name]
	case "header":
		// Ordinary headers arrive only via RequestMeta.Extensions["headers"].
		// They are never read from trusted Attrs.
		raw, _ := in.Meta.Extensions["headers"].(map[string]string)
		if raw == nil {
			return ""
		}
		if v := raw[name]; v != "" {
			return v
		}
		for k, v := range raw {
			if strings.EqualFold(k, name) {
				return v
			}
		}
	}
	return ""
}

func matches(value string, r rule) bool {
	if r.Exact != "" {
		return value == r.Exact
	}
	return strings.HasPrefix(value, r.Prefix)
}

var _ plugin.Factory = Factory{}
var _ plugin.L1Matcher = (*instance)(nil)
