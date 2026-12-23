// Package anthropicmessages implements Anthropic Messages with chat.v1 bridging.
package anthropicmessages

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const defaultMaxJSONBytes = 1 << 20

// Factory registers anthropic-messages@builtin.
type Factory struct{}

func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "anthropic-messages",
		Version:  "builtin",
		Category: plugin.CategoryProtocol,
		Runtime:  plugin.RuntimeBuiltin,
		Stages: []string{
			plugin.StageIdentify, plugin.StageDecode, plugin.StageEncode,
			plugin.StageEncodeUpstream, plugin.StageDecodeUpstream,
		},
		Capabilities: []string{"anthropic.messages.v1", "chat.v1", "http.json", "http.sse"},
		ConfigSchema: `{"type":"object","properties":{"maxJSONBytes":{"type":"integer","minimum":1},"maxOutputs":{"type":"integer","minimum":1}},"additionalProperties":false}`,
	}
}

func (Factory) Operations() protocol.AdapterDecl {
	return protocol.AdapterDecl{
		Name:    "anthropic-messages",
		Version: "builtin",
		Operations: []protocol.OperationDecl{{
			ID:            "anthropic.messages",
			Version:       "1",
			Roles:         []string{protocol.RoleEntry, protocol.RoleUpstream},
			Method:        "POST",
			Path:          "/v1/messages",
			ContentTypes:  []string{"application/json"},
			StreamModes:   []string{"json", "sse"},
			Family:        "chat.v1",
			FamilyVersion: "1",
			Directions: []string{
				protocol.DirectionSameProtocol,
				protocol.DirectionFamilyToUpstream,
				protocol.DirectionEntryToFamily,
			},
			RequiredFeatures: []string{"messages"},
			OptionalFeatures: []string{"tools", "tool_stream", "sse"},
			StateScope:       "none",
			UsageSource:      "upstream_tokens",
			UsageFields:      []string{"input_tokens", "output_tokens"},
			Termination:      []string{"message_stop", "error"},
		}},
	}
}

type config struct {
	MaxJSONBytes int `json:"maxJSONBytes"`
	MaxOutputs   int `json:"maxOutputs"`
}

type instance struct{ cfg config }

func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{MaxJSONBytes: defaultMaxJSONBytes, MaxOutputs: 1}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid anthropic-messages config", err)
		}
	}
	if cfg.MaxJSONBytes <= 0 || cfg.MaxOutputs <= 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "limits must be positive")
	}
	return &instance{cfg: cfg}, nil
}

func (*instance) Close(context.Context) error      { return nil }
func (*instance) Operations() protocol.AdapterDecl { return Factory{}.Operations() }

func (*instance) Identify(_ context.Context, method, path string) (string, error) {
	if method == "POST" && (path == "/v1/messages" || path == "v1/messages") {
		return "anthropic.messages", nil
	}
	return "", plugin.NewError(plugin.KindBusinessReject, "unsupported", "not anthropic messages")
}

func (i *instance) Decode(_ context.Context, body []byte) (meta.RequestMeta, error) {
	if err := i.checkSize(body); err != nil {
		return meta.RequestMeta{}, err
	}
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
		Tools  []any  `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid messages body", err)
	}
	if req.Model == "" {
		return meta.RequestMeta{}, plugin.NewError(plugin.KindBusinessReject, "missing_model", "model is required")
	}
	mode := "json"
	if req.Stream {
		mode = "sse"
	}
	caps := []string{"chat.v1"}
	if len(req.Tools) > 0 {
		caps = append(caps, "tools", "tool_stream")
	}
	return meta.RequestMeta{
		OperationID:  "anthropic.messages",
		RouteKey:     req.Model,
		ResponseMode: mode,
		RequiredCaps: caps,
		Extensions: map[string]any{
			"protocol":   "anthropic-messages",
			"wireFormat": mode,
		},
	}, nil
}

func (i *instance) Encode(_ context.Context, _ int, body []byte) ([]byte, error) {
	return body, i.checkSize(body)
}

// EncodeUpstreamFromChat converts a chat.v1 / OpenAI-shaped body into Messages.
// Multi-output requests are rejected before send when MaxOutputs == 1.
func (i *instance) EncodeUpstream(_ context.Context, in plugin.ExecuteInput) (body []byte, headers map[string]string, err error) {
	if err := i.checkSize(in.Body); err != nil {
		return nil, nil, err
	}
	required, err := protocol.RequiredChatFeatures(in.Body)
	if err != nil {
		return nil, nil, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid body", err)
	}
	supported := []string{"messages", "tools", "tool_stream", "sse"}
	if err := protocol.RejectUnconvertibleFeatures(required, supported); err != nil {
		return nil, nil, plugin.NewError(plugin.KindBusinessReject, "unsupported_feature", err.Error())
	}
	var object map[string]any
	if err := json.Unmarshal(in.Body, &object); err != nil {
		return nil, nil, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid body", err)
	}
	if n, ok := object["n"].(float64); ok && int(n) > i.cfg.MaxOutputs {
		return nil, nil, plugin.NewError(plugin.KindBusinessReject, "unsupported_feature",
			fmt.Sprintf("multi_output n=%d exceeds adapter maxOutputs=%d; reject before send", int(n), i.cfg.MaxOutputs))
	}
	// Anthropic requires max_tokens; map common Chat aliases when absent.
	if object["max_tokens"] == nil {
		if maxOut, ok := object["max_completion_tokens"]; ok {
			object["max_tokens"] = maxOut
			delete(object, "max_completion_tokens")
		} else {
			object["max_tokens"] = 1024
		}
	}
	if tools, ok := object["tools"].([]any); ok {
		object["tools"] = mapOpenAIToolsToAnthropic(tools)
	}
	body, err = json.Marshal(object)
	if err != nil {
		return nil, nil, err
	}
	return body, map[string]string{"Content-Type": "application/json"}, nil
}

func (i *instance) DecodeUpstream(_ context.Context, _ int, headers map[string]string, body []byte) (meta.RequestMeta, error) {
	if err := i.checkSize(body); err != nil {
		return meta.RequestMeta{}, err
	}
	events, err := ChatEventsFromAnthropicSSE(body)
	if err == nil && len(events) > 0 {
		usage := meta.Usage{Availability: meta.UsageMissing, Semantics: "cumulative"}
		for _, event := range events {
			if event.Type == meta.ChatEventUsage && event.Usage != nil {
				usage = *event.Usage
			}
		}
		return meta.RequestMeta{
			Extensions: map[string]any{
				"protocol":    "anthropic-messages",
				"wireFormat":  "sse",
				"chatEvents":  events,
				"usage":       usage,
				"usageSource": "upstream",
			},
		}, nil
	}
	_ = headers
	var response struct {
		Model string `json:"model"`
		Usage *struct {
			Input  *int64 `json:"input_tokens"`
			Output *int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindInvalidOutput, "bad_upstream_json", "invalid messages response", err)
	}
	usage := meta.Usage{Availability: meta.UsageMissing, Semantics: "cumulative"}
	if response.Usage != nil {
		usage.InputTokens = response.Usage.Input
		usage.OutputTokens = response.Usage.Output
		if usage.InputTokens != nil && usage.OutputTokens != nil {
			total := *usage.InputTokens + *usage.OutputTokens
			usage.TotalTokens = &total
			usage.Availability = meta.UsageReported
		} else if usage.InputTokens != nil || usage.OutputTokens != nil {
			usage.Availability = meta.UsagePartial
		}
	}
	return meta.RequestMeta{
		RouteKey: response.Model,
		Extensions: map[string]any{
			"protocol":    "anthropic-messages",
			"usage":       usage,
			"usageSource": "upstream",
		},
	}, nil
}

// ValidateFamilyComboAgainstChat checks direction/feature compatibility with openai-chat.
func ValidateFamilyComboAgainstChat(features []string) error {
	entry := openaichatEntryDecl()
	upstream := Factory{}.Operations().Operations[0]
	return protocol.ValidateFamilyCombo(protocol.FamilyCombo{
		Family:        "chat.v1",
		FamilyVersion: "1",
		EntryOp:       entry,
		UpstreamOp:    upstream,
		Direction:     protocol.DirectionFamilyToUpstream,
		Features:      features,
	})
}

func openaichatEntryDecl() protocol.OperationDecl {
	return protocol.OperationDecl{
		ID:               "openai.chat",
		Family:           "chat.v1",
		FamilyVersion:    "1",
		Directions:       []string{protocol.DirectionEntryToFamily, protocol.DirectionSameProtocol, protocol.DirectionFamilyToUpstream},
		RequiredFeatures: []string{"messages"},
		OptionalFeatures: []string{"tools", "tool_stream", "sse"},
	}
}

func mapOpenAIToolsToAnthropic(tools []any) []any {
	out := make([]any, 0, len(tools))
	for _, tool := range tools {
		object, ok := tool.(map[string]any)
		if !ok {
			out = append(out, tool)
			continue
		}
		if object["type"] == "function" {
			fn, _ := object["function"].(map[string]any)
			out = append(out, map[string]any{
				"name":         fn["name"],
				"description":  fn["description"],
				"input_schema": fn["parameters"],
			})
			continue
		}
		out = append(out, tool)
	}
	return out
}

func (i *instance) checkSize(body []byte) error {
	if len(body) > i.cfg.MaxJSONBytes {
		return plugin.NewError(plugin.KindBusinessReject, "json_too_large", "messages JSON exceeds configured limit")
	}
	return nil
}

var _ plugin.Factory = Factory{}
var _ plugin.Identifier = (*instance)(nil)
var _ plugin.Decoder = (*instance)(nil)
var _ plugin.Encoder = (*instance)(nil)
var _ plugin.UpstreamEncoder = (*instance)(nil)
var _ plugin.UpstreamDecoder = (*instance)(nil)
