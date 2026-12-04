// Package headerinject implements the builtin header-inject Transform plugin.
// Only allow-listed headers may be set; identity, route keys, credentials, and
// usage fields are never writable.
package headerinject

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

var forbiddenHeaders = map[string]struct{}{
	"authorization":            {},
	"proxy-authorization":      {},
	"cookie":                   {},
	"set-cookie":               {},
	"x-inferbraid-subject":     {},
	"x-inferbraid-route-key":   {},
	"x-inferbraid-state-owner": {},
}

// Factory registers header-inject@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "header-inject",
		Version:  "builtin",
		Category: plugin.CategoryTransform,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StagePreRoute, plugin.StageUpstream, plugin.StageResponse},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"allowedHeaders":{"type":"array","items":{"type":"string","minLength":1}},
				"set":{"type":"object"},
				"stages":{"type":"array","items":{"type":"string"}},
				"featureAffecting":{"type":"boolean"},
				"requiresReauth":{"type":"boolean"}
			},
			"required":["allowedHeaders","set"],
			"additionalProperties":false
		}`,
	}
}

type config struct {
	AllowedHeaders   []string          `json:"allowedHeaders"`
	Set              map[string]string `json:"set"`
	Stages           []string          `json:"stages"`
	FeatureAffecting bool              `json:"featureAffecting"`
	RequiresReauth   bool              `json:"requiresReauth"`
}

type instance struct {
	cfg     config
	allowed map[string]struct{}
}

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	var cfg config
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid header-inject config", err)
		}
	}
	if len(cfg.AllowedHeaders) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "allowedHeaders required")
	}
	if len(cfg.Set) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "set headers required")
	}
	allowed := make(map[string]struct{}, len(cfg.AllowedHeaders))
	for _, h := range cfg.AllowedHeaders {
		allowed[strings.ToLower(h)] = struct{}{}
	}
	for name := range cfg.Set {
		lower := strings.ToLower(name)
		if _, ok := forbiddenHeaders[lower]; ok {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "header "+name+" is forbidden")
		}
		if _, ok := allowed[lower]; !ok {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "header "+name+" is not allow-listed")
		}
	}
	if len(cfg.Stages) == 0 {
		cfg.Stages = []string{plugin.StagePreRoute, plugin.StageUpstream, plugin.StageResponse}
	}
	return &instance{cfg: cfg, allowed: allowed}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Transform injects allow-listed headers for the configured stage.
func (i *instance) Transform(_ context.Context, in plugin.TransformInput) (plugin.TransformResult, error) {
	if !stageAllowed(i.cfg.Stages, in.Stage) {
		return plugin.TransformResult{Headers: in.Headers, Body: in.Body, Event: in.Event}, nil
	}
	outHeaders := cloneHeaders(in.Headers)
	for name, value := range i.cfg.Set {
		lower := strings.ToLower(name)
		if _, ok := i.allowed[lower]; !ok {
			return plugin.TransformResult{
				Rejected: true, RejectCode: "unauthorized_rewrite",
				RejectMessage: "attempted write to non-allowed header " + name,
			}, nil
		}
		if _, forbidden := forbiddenHeaders[lower]; forbidden {
			return plugin.TransformResult{
				Rejected: true, RejectCode: "unauthorized_rewrite",
				RejectMessage: "forbidden header " + name,
			}, nil
		}
		outHeaders[name] = value
	}
	// Feature-affecting PreRoute rewrites signal the host to re-extract+authorize.
	if in.Stage == plugin.StagePreRoute && (i.cfg.FeatureAffecting || i.cfg.RequiresReauth) {
		outHeaders["x-inferbraid-reextract"] = "true"
	}
	// Post-pool upstream rewrites ask the host to recheck admission budget/capabilities.
	if in.Stage == plugin.StageUpstream {
		outHeaders["x-inferbraid-recheck-admit"] = "true"
	}
	return plugin.TransformResult{Headers: outHeaders, Body: in.Body, Event: in.Event}, nil
}

func stageAllowed(stages []string, stage string) bool {
	return slices.Contains(stages, stage)
}

func cloneHeaders(in map[string]string) map[string]string {
	out := make(map[string]string, len(in)+2)
	maps.Copy(out, in)
	return out
}

var _ plugin.Factory = Factory{}
var _ plugin.Transformer = (*instance)(nil)
