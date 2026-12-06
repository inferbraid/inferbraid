// Package passthrough implements the builtin byte-stream protocol adapter.
package passthrough

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"strings"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers passthrough@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "passthrough",
		Version:  "builtin",
		Category: plugin.CategoryProtocol,
		Runtime:  plugin.RuntimeBuiltin,
		Stages: []string{
			plugin.StageIdentify,
			plugin.StageDecode,
			plugin.StageEncode,
			plugin.StageEncodeUpstream,
			plugin.StageDecodeUpstream,
		},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"method":{"type":"string"},
				"path":{"type":"string"},
				"routeKey":{"type":"string"},
				"contentTypes":{"type":"array","items":{"type":"string"}},
				"allowStreamForward":{"type":"boolean"},
				"maxReplayBufferBytes":{"type":"integer","minimum":0}
			},
			"additionalProperties":false
		}`,
	}
}

// Operations implements protocol.Declarer for mount acceptance.
func (Factory) Operations() protocol.AdapterDecl {
	return protocol.AdapterDecl{
		Name:    "passthrough",
		Version: "builtin",
		Operations: []protocol.OperationDecl{{
			ID:            "passthrough.raw",
			Version:       "1",
			Roles:         []string{protocol.RoleEntry, protocol.RoleUpstream},
			Method:        "*",
			Path:          "*",
			ContentTypes:  []string{"*/*"},
			StreamModes:   []string{"bytes", "stream"},
			Family:        "passthrough.raw",
			FamilyVersion: "1",
			Directions:    []string{protocol.DirectionSameProtocol},
			StateScope:    "none",
			UsageSource:   "not_applicable",
			Termination:   []string{"stream_close"},
		}},
	}
}

type config struct {
	Method               string   `json:"method"`
	Path                 string   `json:"path"`
	RouteKey             string   `json:"routeKey"`
	ContentTypes         []string `json:"contentTypes"`
	AllowStreamForward   bool     `json:"allowStreamForward"`
	MaxReplayBufferBytes int      `json:"maxReplayBufferBytes"`
}

type instance struct{ cfg config }

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{RouteKey: "raw", AllowStreamForward: true}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid passthrough config", err)
		}
	}
	if cfg.RouteKey == "" {
		cfg.RouteKey = "raw"
	}
	if len(cfg.ContentTypes) == 0 {
		cfg.ContentTypes = []string{"*/*"}
	}
	return &instance{cfg: cfg}, nil
}

func (instance) Close(context.Context) error { return nil }

func (i *instance) Operations() protocol.AdapterDecl {
	decl := Factory{}.Operations()
	if i.cfg.Method != "" {
		decl.Operations[0].Method = i.cfg.Method
	}
	if i.cfg.Path != "" {
		decl.Operations[0].Path = i.cfg.Path
	}
	decl.Operations[0].ContentTypes = append([]string{}, i.cfg.ContentTypes...)
	return decl
}

// AcceptMount reports whether an Entry mount is accepted by this instance.
func (i *instance) AcceptMount(method, path, contentType string) bool {
	if i.cfg.Method != "" && !strings.EqualFold(i.cfg.Method, method) {
		return false
	}
	if i.cfg.Path != "" && normalize(i.cfg.Path) != normalize(path) {
		return false
	}
	if contentType != "" && !contentTypeAllowed(i.cfg.ContentTypes, contentType) {
		return false
	}
	return true
}

// Identify returns a opaque passthrough operation for accepted mounts.
func (i *instance) Identify(_ context.Context, method, path string) (string, error) {
	if method == "" || path == "" {
		return "", plugin.NewError(plugin.KindBusinessReject, "bad_request", "method/path required")
	}
	if !i.AcceptMount(method, path, "") {
		return "", plugin.NewError(plugin.KindBusinessReject, "unsupported", "mount not accepted by passthrough")
	}
	return "passthrough.raw", nil
}

// Decode builds RequestMeta without claiming model/token understanding.
func (i *instance) Decode(_ context.Context, body []byte) (meta.RequestMeta, error) {
	return meta.RequestMeta{
		OperationID: "passthrough.raw",
		RouteKey:    i.cfg.RouteKey,
		Extensions: map[string]any{
			"protocol": "passthrough",
			"bytes":    len(body),
			"usage":    meta.Usage{Availability: meta.UsageNotApplicable},
		},
	}, nil
}

// Encode returns the host body unchanged.
func (instance) Encode(_ context.Context, _ int, body []byte) ([]byte, error) {
	return body, nil
}

// EncodeUpstream forwards bytes when stream/replay policy permits.
func (i *instance) EncodeUpstream(_ context.Context, in plugin.ExecuteInput) (body []byte, headers map[string]string, err error) {
	if i.cfg.MaxReplayBufferBytes > 0 && len(in.Body) > i.cfg.MaxReplayBufferBytes && !i.cfg.AllowStreamForward {
		return nil, nil, plugin.NewError(plugin.KindBusinessReject, "replay_too_large",
			"body exceeds maxReplayBufferBytes and stream forward is disabled; reject before send")
	}
	headers = map[string]string{}
	maps.Copy(headers, in.Headers)
	return in.Body, headers, nil
}

func (instance) DecodeUpstream(_ context.Context, _ int, _ map[string]string, body []byte) (meta.RequestMeta, error) {
	return meta.RequestMeta{
		Extensions: map[string]any{
			"protocol":    "passthrough",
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

func contentTypeAllowed(allowed []string, got string) bool {
	media, _, _ := strings.Cut(got, ";")
	media = strings.TrimSpace(media)
	for _, candidate := range allowed {
		if candidate == "*/*" || strings.EqualFold(candidate, media) {
			return true
		}
	}
	return false
}

var _ plugin.Factory = Factory{}
var _ plugin.Identifier = (*instance)(nil)
var _ plugin.Decoder = (*instance)(nil)
var _ plugin.Encoder = (*instance)(nil)
var _ plugin.UpstreamEncoder = (*instance)(nil)
var _ plugin.UpstreamDecoder = (*instance)(nil)
var _ protocol.Declarer = (*instance)(nil)
