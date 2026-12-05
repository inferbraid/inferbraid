package meta

import (
	"bytes"
	"encoding/json"
)

// UsageAvailability distinguishes an upstream-reported value from absence and
// from operations where token accounting does not apply.
type UsageAvailability string

const (
	UsageReported      UsageAvailability = "reported"
	UsagePartial       UsageAvailability = "partial"
	UsageMissing       UsageAvailability = "missing"
	UsageNotApplicable UsageAvailability = "not_applicable"
)

// Usage contains only token counts reported by the upstream protocol. Pointer
// fields preserve an explicitly reported zero versus a missing count.
type Usage struct {
	Availability UsageAvailability `json:"availability"`
	InputTokens  *int64            `json:"inputTokens,omitempty"`
	OutputTokens *int64            `json:"outputTokens,omitempty"`
	TotalTokens  *int64            `json:"totalTokens,omitempty"`
	Semantics    string            `json:"semantics,omitempty"` // cumulative or incremental
}

// ParseOpenAIChatUsage extracts upstream-reported token counts from a complete
// OpenAI Chat JSON response or from the data frames of an SSE response. It
// never estimates counts. Explicit zero values remain non-nil pointers; a
// partial set is reported as UsagePartial and no usage object as UsageMissing.
func ParseOpenAIChatUsage(payload []byte, stream bool) (Usage, bool) {
	if len(bytes.TrimSpace(payload)) == 0 {
		return Usage{Availability: UsageMissing}, false
	}
	objects := make([][]byte, 0, 2)
	if stream {
		for line := range bytes.SplitSeq(payload, []byte{'\n'}) {
			line = bytes.TrimSpace(line)
			if !bytes.HasPrefix(line, []byte("data:")) {
				continue
			}
			data := bytes.TrimSpace(line[len("data:"):])
			if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
				continue
			}
			objects = append(objects, data)
		}
	} else {
		objects = append(objects, payload)
	}
	empty := Usage{Availability: UsageMissing}
	for _, object := range objects {
		var envelope struct {
			Usage json.RawMessage `json:"usage"`
		}
		if err := json.Unmarshal(object, &envelope); err != nil || len(envelope.Usage) == 0 {
			continue
		}
		var counts struct {
			Input  *int64 `json:"prompt_tokens"`
			Output *int64 `json:"completion_tokens"`
			Total  *int64 `json:"total_tokens"`
		}
		if err := json.Unmarshal(envelope.Usage, &counts); err != nil {
			continue
		}
		if counts.Input == nil && counts.Output == nil && counts.Total == nil {
			continue
		}
		availability := UsagePartial
		if counts.Input != nil && counts.Output != nil && counts.Total != nil {
			availability = UsageReported
		}
		return Usage{
			Availability: availability,
			InputTokens:  counts.Input,
			OutputTokens: counts.Output,
			TotalTokens:  counts.Total,
			Semantics:    "cumulative",
		}, true
	}
	return empty, false
}

// ChatRequest is the minimal chat.v1 operation-family request.
type ChatRequest struct {
	Version         string        `json:"version"`
	Model           string        `json:"model"`
	Messages        []ChatMessage `json:"messages"`
	Tools           []ChatTool    `json:"tools,omitempty"`
	ResponseMode    string        `json:"responseMode,omitempty"`
	MaxOutputTokens *int64        `json:"maxOutputTokens,omitempty"`
}

type ChatMessage struct {
	Role       string             `json:"role"`
	Content    []ChatContentBlock `json:"content"`
	ToolCallID string             `json:"toolCallId,omitempty"`
}

type ChatContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
}

type ChatTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// ChatEventType names the ordered minimal chat.v1 stream events.
type ChatEventType string

const (
	ChatEventContentDelta      ChatEventType = "content_delta"
	ChatEventToolCallStart     ChatEventType = "tool_call_start"
	ChatEventToolArgumentDelta ChatEventType = "tool_argument_delta"
	ChatEventFinishReason      ChatEventType = "finish_reason"
	ChatEventUsage             ChatEventType = "usage"
	ChatEventEnd               ChatEventType = "end"
	ChatEventError             ChatEventType = "error"
)

// ChatEvent is one event in a chat.v1 JSON or SSE response sequence.
type ChatEvent struct {
	Type        ChatEventType `json:"type"`
	OutputIndex int32         `json:"outputIndex,omitempty"`
	BlockIndex  int32         `json:"blockIndex,omitempty"`
	Text        string        `json:"text,omitempty"`
	CallID      string        `json:"callId,omitempty"`
	ToolName    string        `json:"toolName,omitempty"`
	Arguments   string        `json:"arguments,omitempty"`
	Reason      string        `json:"reason,omitempty"`
	Usage       *Usage        `json:"usage,omitempty"`
	ErrorCode   string        `json:"errorCode,omitempty"`
	Message     string        `json:"message,omitempty"`
}

// CapabilitySupport preserves supported, unsupported, and unknown.
type CapabilitySupport string

const (
	CapabilityUnknown     CapabilitySupport = "unknown"
	CapabilitySupported   CapabilitySupport = "supported"
	CapabilityUnsupported CapabilitySupport = "unsupported"
)
