// Package openaiembeddings implements the OpenAI Embeddings protocol adapter.
package openaiembeddings

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const defaultMaxJSONBytes = 1 << 20

// Factory registers openai-embeddings@builtin.
type Factory struct{}

func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "openai-embeddings",
		Version:  "builtin",
		Category: plugin.CategoryProtocol,
		Runtime:  plugin.RuntimeBuiltin,
		Stages: []string{
			plugin.StageIdentify, plugin.StageDecode, plugin.StageEncode,
			plugin.StageEncodeUpstream, plugin.StageDecodeUpstream,
		},
		Capabilities: []string{"embeddings.v1", "http.json"},
		ConfigSchema: `{"type":"object","properties":{"maxJSONBytes":{"type":"integer","minimum":1},"modelAliases":{"type":"object"}},"additionalProperties":false}`,
	}
}

func (Factory) Operations() protocol.AdapterDecl {
	return protocol.AdapterDecl{
		Name:    "openai-embeddings",
		Version: "builtin",
		Operations: []protocol.OperationDecl{{
			ID:               "openai.embeddings",
			Version:          "1",
			Roles:            []string{protocol.RoleEntry, protocol.RoleUpstream},
			Method:           "POST",
			Path:             "/v1/embeddings",
			ContentTypes:     []string{"application/json"},
			StreamModes:      []string{"json"},
			Family:           "embeddings.v1",
			FamilyVersion:    "1",
			Directions:       []string{protocol.DirectionSameProtocol},
			RequiredFeatures: []string{"input"},
			StateScope:       "none",
			UsageSource:      "upstream_tokens",
			UsageFields:      []string{"prompt_tokens", "total_tokens"},
			Termination:      []string{"json_complete"},
		}},
	}
}

type config struct {
	MaxJSONBytes int               `json:"maxJSONBytes"`
	ModelAliases map[string]string `json:"modelAliases"`
}

type instance struct {
	cfg            config
	reverseAliases map[string]string
}

func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{MaxJSONBytes: defaultMaxJSONBytes}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid openai-embeddings config", err)
		}
	}
	if cfg.MaxJSONBytes <= 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "maxJSONBytes must be positive")
	}
	reverse := make(map[string]string, len(cfg.ModelAliases))
	for external, upstream := range cfg.ModelAliases {
		reverse[upstream] = external
	}
	return &instance{cfg: cfg, reverseAliases: reverse}, nil
}

func (*instance) Close(context.Context) error      { return nil }
func (*instance) Operations() protocol.AdapterDecl { return Factory{}.Operations() }

func (*instance) Identify(_ context.Context, method, path string) (string, error) {
	if method == "POST" && (path == "/v1/embeddings" || path == "v1/embeddings") {
		return "openai.embeddings", nil
	}
	return "", plugin.NewError(plugin.KindBusinessReject, "unsupported", "not openai embeddings")
}

func (i *instance) Decode(_ context.Context, body []byte) (meta.RequestMeta, error) {
	if err := i.checkSize(body); err != nil {
		return meta.RequestMeta{}, err
	}
	var req struct {
		Model string `json:"model"`
		Input any    `json:"input"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid embeddings body", err)
	}
	if req.Model == "" {
		return meta.RequestMeta{}, plugin.NewError(plugin.KindBusinessReject, "missing_model", "model is required")
	}
	if req.Input == nil {
		return meta.RequestMeta{}, plugin.NewError(plugin.KindBusinessReject, "missing_input", "input is required")
	}
	return meta.RequestMeta{
		OperationID:  "openai.embeddings",
		RouteKey:     req.Model,
		ResponseMode: "json",
		RequiredCaps: []string{"embeddings.v1"},
		Extensions: map[string]any{
			"protocol": "openai-embeddings",
		},
	}, nil
}

func (i *instance) Encode(_ context.Context, _ int, body []byte) ([]byte, error) {
	ordered, err := protocol.PreserveEmbeddingOrder(body)
	if err != nil {
		return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_embeddings", "preserve embedding order", err)
	}
	var object map[string]any
	if err := json.Unmarshal(ordered, &object); err != nil {
		return nil, err
	}
	if model, ok := object["model"].(string); ok {
		if external := i.reverseAliases[model]; external != "" {
			object["model"] = external
		}
	}
	return json.Marshal(object)
}

func (i *instance) EncodeUpstream(_ context.Context, in plugin.ExecuteInput) (body []byte, headers map[string]string, err error) {
	if err := i.checkSize(in.Body); err != nil {
		return nil, nil, err
	}
	var object map[string]any
	if err := json.Unmarshal(in.Body, &object); err != nil {
		return nil, nil, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid embeddings body", err)
	}
	if model, _ := object["model"].(string); model != "" {
		if alias := i.cfg.ModelAliases[model]; alias != "" {
			object["model"] = alias
		}
	}
	body, err = json.Marshal(object)
	if err != nil {
		return nil, nil, err
	}
	return body, map[string]string{"Content-Type": "application/json"}, nil
}

func (i *instance) DecodeUpstream(_ context.Context, _ int, _ map[string]string, body []byte) (meta.RequestMeta, error) {
	if err := i.checkSize(body); err != nil {
		return meta.RequestMeta{}, err
	}
	ordered, err := protocol.PreserveEmbeddingOrder(body)
	if err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindInvalidOutput, "bad_embeddings", "preserve embedding order", err)
	}
	var response struct {
		Model string `json:"model"`
		Usage *struct {
			PromptTokens *int64 `json:"prompt_tokens"`
			TotalTokens  *int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(ordered, &response); err != nil {
		return meta.RequestMeta{}, err
	}
	usage := meta.Usage{Availability: meta.UsageMissing, Semantics: "cumulative"}
	if response.Usage != nil {
		usage.InputTokens = response.Usage.PromptTokens
		usage.TotalTokens = response.Usage.TotalTokens
		reported := 0
		if usage.InputTokens != nil {
			reported++
		}
		if usage.TotalTokens != nil {
			reported++
		}
		switch reported {
		case 2:
			usage.Availability = meta.UsageReported
		case 0:
			usage.Availability = meta.UsageMissing
		default:
			usage.Availability = meta.UsagePartial
		}
	}
	external := response.Model
	if mapped := i.reverseAliases[response.Model]; mapped != "" {
		external = mapped
	}
	return meta.RequestMeta{
		RouteKey: external,
		Extensions: map[string]any{
			"protocol":    "openai-embeddings",
			"usage":       usage,
			"usageSource": "upstream",
		},
	}, nil
}

func (i *instance) checkSize(body []byte) error {
	if len(body) > i.cfg.MaxJSONBytes {
		return plugin.NewError(plugin.KindBusinessReject, "json_too_large", "embeddings JSON exceeds configured limit")
	}
	return nil
}

var _ plugin.Factory = Factory{}
var _ plugin.Identifier = (*instance)(nil)
var _ plugin.Decoder = (*instance)(nil)
var _ plugin.Encoder = (*instance)(nil)
var _ plugin.UpstreamEncoder = (*instance)(nil)
var _ plugin.UpstreamDecoder = (*instance)(nil)
