package openaichat

import (
	"context"
	"encoding/json"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// SupportedChatFeatures are features this adapter can convert for M3.
var SupportedChatFeatures = []string{"messages", "tools", "tool_stream", "sse"}

// DecodeToolStream projects upstream OpenAI tool SSE into chat.v1 events.
func (i *instance) DecodeToolStream(_ context.Context, body []byte) ([]meta.ChatEvent, error) {
	if len(body) > i.cfg.MaxJSONBytes {
		return nil, plugin.NewError(plugin.KindBusinessReject, "json_too_large", "chat JSON exceeds configured limit")
	}
	return protocol.ChatEventsFromOpenAIToolSSE(body)
}

// EncodeToolStream renders chat.v1 tool events as OpenAI SSE for the client.
func (i *instance) EncodeToolStream(_ context.Context, model string, events []meta.ChatEvent) ([]byte, error) {
	external := i.externalModel(model)
	return protocol.OpenAISSEFromChatEvents(external, events)
}

// ValidateBeforeSend rejects unconvertible required features before upstream send.
func (*instance) ValidateBeforeSend(body []byte) error {
	required, err := protocol.RequiredChatFeatures(body)
	if err != nil {
		return plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid chat body", err)
	}
	if err := protocol.RejectUnconvertibleFeatures(required, SupportedChatFeatures); err != nil {
		return plugin.NewError(plugin.KindBusinessReject, "unsupported_feature", err.Error())
	}
	return nil
}

// ExtractTools reports whether the request declares tools (for RequiredCaps).
func ExtractTools(body []byte) (hasTools bool, err error) {
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		return false, err
	}
	tools, _ := object["tools"].([]any)
	return len(tools) > 0, nil
}
