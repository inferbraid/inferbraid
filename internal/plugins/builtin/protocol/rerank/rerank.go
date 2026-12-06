// Package rerank implements a declared rerank protocol adapter.
package rerank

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

// Factory registers rerank@builtin.
type Factory struct{}

func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "rerank",
		Version:  "builtin",
		Category: plugin.CategoryProtocol,
		Runtime:  plugin.RuntimeBuiltin,
		Stages: []string{
			plugin.StageIdentify, plugin.StageDecode, plugin.StageEncode,
			plugin.StageEncodeUpstream, plugin.StageDecodeUpstream,
		},
		Capabilities: []string{"rerank.v1", "http.json"},
		ConfigSchema: `{"type":"object","properties":{"maxJSONBytes":{"type":"integer","minimum":1},"upstreamPath":{"type":"string"}},"additionalProperties":false}`,
	}
}

func (Factory) Operations() protocol.AdapterDecl {
	return protocol.AdapterDecl{
		Name:    "rerank",
		Version: "builtin",
		Operations: []protocol.OperationDecl{{
			ID:               "rerank.v1",
			Version:          "1",
			Roles:            []string{protocol.RoleEntry, protocol.RoleUpstream},
			Method:           "POST",
			Path:             "/v1/rerank",
			ContentTypes:     []string{"application/json"},
			StreamModes:      []string{"json"},
			Family:           "rerank.v1",
			FamilyVersion:    "1",
			Directions:       []string{protocol.DirectionSameProtocol},
			RequiredFeatures: []string{"query", "documents"},
			StateScope:       "none",
			UsageSource:      "not_applicable",
			UsageFields:      nil,
			Termination:      []string{"json_complete"},
		}},
	}
}

type config struct {
	MaxJSONBytes int    `json:"maxJSONBytes"`
	UpstreamPath string `json:"upstreamPath"`
}

type instance struct {
	cfg           config
	documentCount int
}

func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{MaxJSONBytes: defaultMaxJSONBytes, UpstreamPath: "/v1/rerank"}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid rerank config", err)
		}
	}
	if cfg.MaxJSONBytes <= 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "maxJSONBytes must be positive")
	}
	return &instance{cfg: cfg}, nil
}

func (*instance) Close(context.Context) error      { return nil }
func (*instance) Operations() protocol.AdapterDecl { return Factory{}.Operations() }

func (*instance) Identify(_ context.Context, method, path string) (string, error) {
	if method == "POST" && (path == "/v1/rerank" || path == "v1/rerank") {
		return "rerank.v1", nil
	}
	return "", plugin.NewError(plugin.KindBusinessReject, "unsupported", "not rerank")
}

func (i *instance) Decode(_ context.Context, body []byte) (meta.RequestMeta, error) {
	if err := i.checkSize(body); err != nil {
		return meta.RequestMeta{}, err
	}
	var req struct {
		Model     string `json:"model"`
		Query     string `json:"query"`
		Documents []any  `json:"documents"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid rerank body", err)
	}
	if req.Query == "" || len(req.Documents) == 0 {
		return meta.RequestMeta{}, plugin.NewError(plugin.KindBusinessReject, "bad_request", "query and documents are required")
	}
	i.documentCount = len(req.Documents)
	routeKey := req.Model
	if routeKey == "" {
		routeKey = "rerank"
	}
	return meta.RequestMeta{
		OperationID:  "rerank.v1",
		RouteKey:     routeKey,
		ResponseMode: "json",
		RequiredCaps: []string{"rerank.v1"},
		Extensions: map[string]any{
			"protocol":      "rerank",
			"documentCount": i.documentCount,
			"usage": meta.Usage{
				Availability: meta.UsageNotApplicable,
			},
		},
	}, nil
}

func (i *instance) Encode(_ context.Context, _ int, body []byte) ([]byte, error) {
	if _, err := protocol.PreserveRerankIndexes(body, i.documentCount); err != nil {
		return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_rerank", "preserve document indexes", err)
	}
	return body, nil
}

func (i *instance) EncodeUpstream(_ context.Context, in plugin.ExecuteInput) (body []byte, headers map[string]string, err error) {
	if err := i.checkSize(in.Body); err != nil {
		return nil, nil, err
	}
	headers = map[string]string{"Content-Type": "application/json"}
	maps.Copy(headers, in.Headers)
	if i.cfg.UpstreamPath != "" {
		headers["X-Inferbraid-Upstream-Path"] = i.cfg.UpstreamPath
	}
	return in.Body, headers, nil
}

func (i *instance) DecodeUpstream(_ context.Context, _ int, _ map[string]string, body []byte) (meta.RequestMeta, error) {
	if err := i.checkSize(body); err != nil {
		return meta.RequestMeta{}, err
	}
	if _, err := protocol.PreserveRerankIndexes(body, i.documentCount); err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindInvalidOutput, "bad_rerank", "preserve document indexes", err)
	}
	// Never invent Usage for non-token rerank operations.
	return meta.RequestMeta{
		Extensions: map[string]any{
			"protocol":    "rerank",
			"usage":       meta.Usage{Availability: meta.UsageNotApplicable},
			"usageSource": "not_applicable",
		},
	}, nil
}

func (i *instance) checkSize(body []byte) error {
	if len(body) > i.cfg.MaxJSONBytes {
		return plugin.NewError(plugin.KindBusinessReject, "json_too_large", "rerank JSON exceeds configured limit")
	}
	return nil
}

var _ plugin.Factory = Factory{}
var _ plugin.Identifier = (*instance)(nil)
var _ plugin.Decoder = (*instance)(nil)
var _ plugin.Encoder = (*instance)(nil)
var _ plugin.UpstreamEncoder = (*instance)(nil)
var _ plugin.UpstreamDecoder = (*instance)(nil)
