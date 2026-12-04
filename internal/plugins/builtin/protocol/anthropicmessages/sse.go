package anthropicmessages

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

// ChatEventsFromAnthropicSSE maps Messages SSE tool events into chat.v1 while
// preserving call IDs, argument deltas, indexes, finish, and errors.
func ChatEventsFromAnthropicSSE(body []byte) ([]meta.ChatEvent, error) {
	var events []meta.ChatEvent
	var currentCallID string
	for line := range bytes.SplitSeq(body, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if !bytes.HasPrefix(trimmed, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
		if len(payload) == 0 {
			continue
		}
		var frame map[string]any
		if err := json.Unmarshal(payload, &frame); err != nil {
			return nil, fmt.Errorf("bad anthropic sse: %w", err)
		}
		switch frame["type"] {
		case "content_block_start":
			index := asInt32(frame["index"])
			block, _ := frame["content_block"].(map[string]any)
			if block["type"] == "tool_use" {
				currentCallID, _ = block["id"].(string)
				name, _ := block["name"].(string)
				events = append(events, meta.ChatEvent{
					Type:       meta.ChatEventToolCallStart,
					BlockIndex: index,
					CallID:     currentCallID,
					ToolName:   name,
				})
			}
		case "content_block_delta":
			index := asInt32(frame["index"])
			delta, _ := frame["delta"].(map[string]any)
			switch delta["type"] {
			case "input_json_delta":
				partial, _ := delta["partial_json"].(string)
				events = append(events, meta.ChatEvent{
					Type:       meta.ChatEventToolArgumentDelta,
					BlockIndex: index,
					CallID:     currentCallID,
					Arguments:  partial,
				})
			case "text_delta":
				text, _ := delta["text"].(string)
				events = append(events, meta.ChatEvent{
					Type:       meta.ChatEventContentDelta,
					BlockIndex: index,
					Text:       text,
				})
			}
		case "message_delta":
			delta, _ := frame["delta"].(map[string]any)
			if stop, _ := delta["stop_reason"].(string); stop != "" {
				reason := stop
				if stop == "tool_use" {
					reason = "tool_calls"
				}
				events = append(events, meta.ChatEvent{
					Type:   meta.ChatEventFinishReason,
					Reason: reason,
				})
			}
			if usage, ok := frame["usage"].(map[string]any); ok {
				events = append(events, meta.ChatEvent{
					Type:  meta.ChatEventUsage,
					Usage: usageFromMap(usage),
				})
			}
		case "message_stop":
			events = append(events, meta.ChatEvent{Type: meta.ChatEventEnd})
		case "error":
			errObj, _ := frame["error"].(map[string]any)
			code, _ := errObj["type"].(string)
			message, _ := errObj["message"].(string)
			events = append(events, meta.ChatEvent{
				Type:      meta.ChatEventError,
				ErrorCode: code,
				Message:   message,
			})
		}
	}
	return events, nil
}

func asInt32(value any) int32 {
	switch typed := value.(type) {
	case float64:
		return clampInt32(int64(typed))
	case int:
		return clampInt32(int64(typed))
	case int32:
		return typed
	case int64:
		return clampInt32(typed)
	default:
		return 0
	}
}

func clampInt32(v int64) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < math.MinInt32 {
		return math.MinInt32
	}
	return int32(v)
}

func usageFromMap(values map[string]any) *meta.Usage {
	usage := &meta.Usage{Availability: meta.UsagePartial, Semantics: "cumulative"}
	if input, ok := asInt64Ptr(values["input_tokens"]); ok {
		usage.InputTokens = input
	}
	if output, ok := asInt64Ptr(values["output_tokens"]); ok {
		usage.OutputTokens = output
	}
	if usage.InputTokens != nil && usage.OutputTokens != nil {
		total := *usage.InputTokens + *usage.OutputTokens
		usage.TotalTokens = &total
		usage.Availability = meta.UsageReported
	}
	return usage
}

func asInt64Ptr(value any) (*int64, bool) {
	switch typed := value.(type) {
	case float64:
		v := int64(typed)
		return &v, true
	case int64:
		v := typed
		return &v, true
	case int:
		v := int64(typed)
		return &v, true
	default:
		return nil, false
	}
}
