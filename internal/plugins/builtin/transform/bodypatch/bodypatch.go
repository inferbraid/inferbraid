// Package bodypatch implements the builtin body-patch Transform plugin.
// Only allow-listed JSON fields may change. Subject, route key, state ownership,
// credentials, and real Usage events are never rewritten.
package bodypatch

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

var forbiddenFields = map[string]struct{}{
	"subject":       {},
	"routeKey":      {},
	"route_key":     {},
	"stateOwner":    {},
	"state_owner":   {},
	"usage":         {},
	"authorization": {},
}

// Factory registers body-patch@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "body-patch",
		Version:  "builtin",
		Category: plugin.CategoryTransform,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StagePreRoute, plugin.StageUpstream, plugin.StageResponse},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"allowedFields":{"type":"array","items":{"type":"string","minLength":1}},
				"set":{"type":"object"},
				"stages":{"type":"array","items":{"type":"string"}},
				"maxWindowBytes":{"type":"integer","minimum":1},
				"featureAffecting":{"type":"boolean"}
			},
			"required":["allowedFields"],
			"additionalProperties":false
		}`,
	}
}

type config struct {
	AllowedFields    []string       `json:"allowedFields"`
	Set              map[string]any `json:"set"`
	Stages           []string       `json:"stages"`
	MaxWindowBytes   int            `json:"maxWindowBytes"`
	FeatureAffecting bool           `json:"featureAffecting"`
}

type instance struct {
	cfg     config
	allowed map[string]struct{}
}

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{MaxWindowBytes: 4096}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid body-patch config", err)
		}
	}
	if len(cfg.AllowedFields) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "allowedFields required")
	}
	allowed := make(map[string]struct{}, len(cfg.AllowedFields))
	for _, f := range cfg.AllowedFields {
		if _, bad := forbiddenFields[f]; bad {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "field "+f+" is forbidden")
		}
		allowed[f] = struct{}{}
	}
	for field := range cfg.Set {
		if _, ok := allowed[field]; !ok {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "field "+field+" is not allow-listed")
		}
		if _, bad := forbiddenFields[field]; bad {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "field "+field+" is forbidden")
		}
	}
	if cfg.MaxWindowBytes <= 0 {
		cfg.MaxWindowBytes = 4096
	}
	if len(cfg.Stages) == 0 {
		cfg.Stages = []string{plugin.StagePreRoute, plugin.StageUpstream, plugin.StageResponse}
	}
	return &instance{cfg: cfg, allowed: allowed}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Transform patches allow-listed body fields or bounded stream event text.
func (i *instance) Transform(_ context.Context, in plugin.TransformInput) (plugin.TransformResult, error) {
	if !stageAllowed(i.cfg.Stages, in.Stage) {
		return plugin.TransformResult{Headers: in.Headers, Body: in.Body, Event: in.Event}, nil
	}

	// Streaming response: only bounded event windows; never rewrite Usage.
	if in.Event != nil {
		return i.transformEvent(in)
	}

	if len(in.Body) == 0 && len(i.cfg.Set) == 0 {
		return plugin.TransformResult{Headers: in.Headers, Body: in.Body}, nil
	}
	if len(in.Body) > i.cfg.MaxWindowBytes {
		return plugin.TransformResult{
			Rejected: true, RejectCode: "window_exceeded",
			RejectMessage: "body exceeds bounded transform window",
		}, nil
	}

	var obj map[string]any
	if len(in.Body) > 0 {
		if err := json.Unmarshal(in.Body, &obj); err != nil {
			return plugin.TransformResult{
				Rejected: true, RejectCode: "invalid_body",
				RejectMessage: "body-patch requires JSON object bodies",
			}, nil
		}
	} else {
		obj = map[string]any{}
	}
	for field := range obj {
		if _, forbidden := forbiddenFields[field]; forbidden && i.cfg.Set[field] != nil {
			return plugin.TransformResult{
				Rejected: true, RejectCode: "unauthorized_rewrite",
				RejectMessage: "cannot rewrite protected field " + field,
			}, nil
		}
	}
	for field, value := range i.cfg.Set {
		if _, ok := i.allowed[field]; !ok {
			return plugin.TransformResult{
				Rejected: true, RejectCode: "unauthorized_rewrite",
				RejectMessage: "field " + field + " is not allow-listed",
			}, nil
		}
		obj[field] = value
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return plugin.TransformResult{}, plugin.WrapError(plugin.KindInternal, "marshal", "body patch marshal failed", err)
	}
	headers := cloneHeaders(in.Headers)
	if in.Stage == plugin.StagePreRoute && i.cfg.FeatureAffecting {
		headers["x-inferbraid-reextract"] = "true"
	}
	if in.Stage == plugin.StageUpstream {
		headers["x-inferbraid-recheck-admit"] = "true"
	}
	return plugin.TransformResult{Headers: headers, Body: out, Event: nil}, nil
}

func (i *instance) transformEvent(in plugin.TransformInput) (plugin.TransformResult, error) {
	ev := *in.Event
	switch ev.Type {
	case meta.ChatEventUsage, meta.ChatEventEnd:
		// Never rewrite real Usage or terminal ownership events.
		return plugin.TransformResult{Headers: in.Headers, Body: in.Body, Event: &ev}, nil
	case meta.ChatEventError:
		// After commit / terminal intercept: pass through protocol termination.
		return plugin.TransformResult{Headers: in.Headers, Body: in.Body, Event: &ev}, nil
	case meta.ChatEventContentDelta:
		if len(ev.Text) > i.cfg.MaxWindowBytes {
			return plugin.TransformResult{
				Rejected: true, RejectCode: "window_exceeded",
				RejectMessage: "stream window exceeds bound; terminate per protocol",
			}, nil
		}
		if patch, ok := i.cfg.Set["text"].(string); ok {
			if _, allowed := i.allowed["text"]; !allowed {
				return plugin.TransformResult{
					Rejected: true, RejectCode: "unauthorized_rewrite",
					RejectMessage: "text field not allow-listed",
				}, nil
			}
			ev.Text = patch
		}
		return plugin.TransformResult{Headers: in.Headers, Body: in.Body, Event: &ev}, nil
	default:
		return plugin.TransformResult{Headers: in.Headers, Body: in.Body, Event: &ev}, nil
	}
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
