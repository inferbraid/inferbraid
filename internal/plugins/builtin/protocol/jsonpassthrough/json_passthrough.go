// Package jsonpassthrough implements bounded JSON path-based passthrough.
package jsonpassthrough

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const defaultMaxJSONBytes = 1 << 20

// Factory registers json-passthrough@builtin.
type Factory struct{}

func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "json-passthrough",
		Version:  "builtin",
		Category: plugin.CategoryProtocol,
		Runtime:  plugin.RuntimeBuiltin,
		Stages: []string{
			plugin.StageIdentify, plugin.StageDecode, plugin.StageEncode,
			plugin.StageEncodeUpstream, plugin.StageDecodeUpstream,
		},
		Capabilities: []string{"http.json"},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"maxJSONBytes":{"type":"integer","minimum":1},
				"method":{"type":"string"},
				"path":{"type":"string"},
				"routeKey":{"type":"string"},
				"contentType":{"type":"string"}
			},
			"required":["method","path","routeKey"],
			"additionalProperties":false
		}`,
	}
}

func (f Factory) Operations() protocol.AdapterDecl {
	return protocol.AdapterDecl{
		Name:    "json-passthrough",
		Version: "builtin",
		Operations: []protocol.OperationDecl{{
			ID:            "json.passthrough",
			Version:       "1",
			Roles:         []string{protocol.RoleEntry, protocol.RoleUpstream},
			Method:        "*",
			Path:          "*",
			ContentTypes:  []string{"application/json"},
			StreamModes:   []string{"json"},
			Family:        "passthrough.json",
			FamilyVersion: "1",
			Directions:    []string{protocol.DirectionSameProtocol},
			StateScope:    "none",
			UsageSource:   "not_applicable",
			Termination:   []string{"json_complete"},
		}},
	}
}

type config struct {
	MaxJSONBytes int    `json:"maxJSONBytes"`
	Method       string `json:"method"`
	Path         string `json:"path"`
	RouteKey     string `json:"routeKey"`
	ContentType  string `json:"contentType"`
}

type instance struct{ cfg config }

func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{MaxJSONBytes: defaultMaxJSONBytes, ContentType: "application/json"}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "json-passthrough requires method/path/routeKey")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid json-passthrough config", err)
	}
	if cfg.MaxJSONBytes <= 0 || cfg.Method == "" || cfg.Path == "" || cfg.RouteKey == "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "method/path/routeKey and positive maxJSONBytes required")
	}
	if cfg.ContentType == "" {
		cfg.ContentType = "application/json"
	}
	return &instance{cfg: cfg}, nil
}

func (*instance) Close(context.Context) error { return nil }

func (i *instance) Operations() protocol.AdapterDecl {
	decl := Factory{}.Operations()
	decl.Operations[0].Method = i.cfg.Method
	decl.Operations[0].Path = i.cfg.Path
	decl.Operations[0].ContentTypes = []string{i.cfg.ContentType}
	return decl
}

func (i *instance) Identify(_ context.Context, method, path string) (string, error) {
	if method == i.cfg.Method && normalize(path) == normalize(i.cfg.Path) {
		return "json.passthrough", nil
	}
	return "", plugin.NewError(plugin.KindBusinessReject, "unsupported", "path not mounted for json-passthrough")
}

func (i *instance) Decode(_ context.Context, body []byte) (meta.RequestMeta, error) {
	if len(body) > i.cfg.MaxJSONBytes {
		return meta.RequestMeta{}, plugin.NewError(plugin.KindBusinessReject, "json_too_large", "JSON exceeds configured limit")
	}
	if len(body) > 0 && !json.Valid(body) {
		return meta.RequestMeta{}, plugin.NewError(plugin.KindBusinessReject, "bad_json", "body must be valid JSON")
	}
	// Deliberately does not require or inject model.
	return meta.RequestMeta{
		OperationID:  "json.passthrough",
		RouteKey:     i.cfg.RouteKey,
		ResponseMode: "json",
		Extensions: map[string]any{
			"protocol": "json-passthrough",
			"bytes":    len(body),
			"usage":    meta.Usage{Availability: meta.UsageNotApplicable},
		},
	}, nil
}

func (*instance) Encode(_ context.Context, _ int, body []byte) ([]byte, error) {
	if len(body) > 0 && !json.Valid(body) {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_json", "response must be valid JSON")
	}
	return body, nil
}

func (i *instance) EncodeUpstream(_ context.Context, in plugin.ExecuteInput) (body []byte, headers map[string]string, err error) {
	if len(in.Body) > i.cfg.MaxJSONBytes {
		return nil, nil, plugin.NewError(plugin.KindBusinessReject, "json_too_large", "JSON exceeds configured limit")
	}
	if len(in.Body) > 0 && !json.Valid(in.Body) {
		return nil, nil, plugin.NewError(plugin.KindBusinessReject, "bad_json", "body must be valid JSON")
	}
	headers = map[string]string{"Content-Type": i.cfg.ContentType}
	maps.Copy(headers, in.Headers)
	return in.Body, headers, nil
}

func (*instance) DecodeUpstream(_ context.Context, _ int, _ map[string]string, body []byte) (meta.RequestMeta, error) {
	return meta.RequestMeta{
		Extensions: map[string]any{
			"protocol":    "json-passthrough",
			"usage":       meta.Usage{Availability: meta.UsageNotApplicable},
			"usageSource": "not_applicable",
			"bytes":       len(body),
		},
	}, nil
}

func normalize(path string) string {
	if path != "" && path[0] != '/' {
		return "/" + path
	}
	return path
}

var _ plugin.Factory = Factory{}
var _ plugin.Identifier = (*instance)(nil)
var _ plugin.Decoder = (*instance)(nil)
var _ plugin.Encoder = (*instance)(nil)
var _ plugin.UpstreamEncoder = (*instance)(nil)
var _ plugin.UpstreamDecoder = (*instance)(nil)
