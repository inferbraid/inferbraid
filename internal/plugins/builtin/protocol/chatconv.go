package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

// OpenAIToolStreamEvent is one OpenAI chat.completion.chunk tool-related view.
type OpenAIToolStreamEvent struct {
	CallID    string
	ToolName  string
	Arguments string
	Index     int
	Finish    string
	IsError   bool
	ErrorCode string
	Message   string
}

// ChatEventsFromOpenAIToolSSE projects OpenAI tool-call SSE chunks into chat.v1
// events while preserving call IDs, argument deltas, indexes, finish, and errors.
func ChatEventsFromOpenAIToolSSE(body []byte) ([]meta.ChatEvent, error) {
	var events []meta.ChatEvent
	for line := range bytes.SplitSeq(body, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if !bytes.HasPrefix(trimmed, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
		if bytes.Equal(payload, []byte("[DONE]")) {
			events = append(events, meta.ChatEvent{Type: meta.ChatEventEnd})
			continue
		}
		var chunk openAIStreamChunk
		if err := json.Unmarshal(payload, &chunk); err != nil {
			return nil, fmt.Errorf("bad openai tool sse: %w", err)
		}
		for _, choice := range chunk.Choices {
			if choice.Error != nil {
				events = append(events, meta.ChatEvent{
					Type:      meta.ChatEventError,
					ErrorCode: choice.Error.Code,
					Message:   choice.Error.Message,
				})
				continue
			}
			for _, tool := range choice.Delta.ToolCalls {
				idx := clampToInt32(tool.Index)
				if tool.ID != "" || tool.Function.Name != "" {
					events = append(events, meta.ChatEvent{
						Type:        meta.ChatEventToolCallStart,
						OutputIndex: 0,
						BlockIndex:  idx,
						CallID:      tool.ID,
						ToolName:    tool.Function.Name,
					})
				}
				if tool.Function.Arguments != "" {
					events = append(events, meta.ChatEvent{
						Type:        meta.ChatEventToolArgumentDelta,
						OutputIndex: 0,
						BlockIndex:  idx,
						CallID:      tool.ID,
						Arguments:   tool.Function.Arguments,
					})
				}
			}
			if choice.Delta.Content != "" {
				events = append(events, meta.ChatEvent{
					Type: meta.ChatEventContentDelta,
					Text: choice.Delta.Content,
				})
			}
			if choice.FinishReason != "" {
				events = append(events, meta.ChatEvent{
					Type:   meta.ChatEventFinishReason,
					Reason: choice.FinishReason,
				})
			}
		}
		if chunk.Usage != nil {
			usage := meta.Usage{Availability: meta.UsagePartial, Semantics: "cumulative"}
			usage.InputTokens = chunk.Usage.PromptTokens
			usage.OutputTokens = chunk.Usage.CompletionTokens
			usage.TotalTokens = chunk.Usage.TotalTokens
			events = append(events, meta.ChatEvent{Type: meta.ChatEventUsage, Usage: &usage})
		}
	}
	return events, nil
}

// OpenAISSEFromChatEvents encodes chat.v1 tool events as OpenAI SSE chunks.
func OpenAISSEFromChatEvents(model string, events []meta.ChatEvent) ([]byte, error) {
	var buf bytes.Buffer
	for _, event := range events {
		switch event.Type {
		case meta.ChatEventToolCallStart:
			chunk := openAIStreamChunk{
				Model: model,
				Choices: []openAIStreamChoice{{
					Delta: openAIStreamDelta{ToolCalls: []openAIToolCall{{
						Index: int(event.BlockIndex),
						ID:    event.CallID,
						Type:  "function",
						Function: openAIFunction{
							Name: event.ToolName,
						},
					}}},
				}},
			}
			if err := writeSSEData(&buf, chunk); err != nil {
				return nil, err
			}
		case meta.ChatEventToolArgumentDelta:
			chunk := openAIStreamChunk{
				Model: model,
				Choices: []openAIStreamChoice{{
					Delta: openAIStreamDelta{ToolCalls: []openAIToolCall{{
						Index: int(event.BlockIndex),
						ID:    event.CallID,
						Type:  "function",
						Function: openAIFunction{
							Arguments: event.Arguments,
						},
					}}},
				}},
			}
			if err := writeSSEData(&buf, chunk); err != nil {
				return nil, err
			}
		case meta.ChatEventContentDelta:
			chunk := openAIStreamChunk{
				Model: model,
				Choices: []openAIStreamChoice{{
					Delta: openAIStreamDelta{Content: event.Text},
				}},
			}
			if err := writeSSEData(&buf, chunk); err != nil {
				return nil, err
			}
		case meta.ChatEventFinishReason:
			chunk := openAIStreamChunk{
				Model: model,
				Choices: []openAIStreamChoice{{
					FinishReason: event.Reason,
				}},
			}
			if err := writeSSEData(&buf, chunk); err != nil {
				return nil, err
			}
		case meta.ChatEventError:
			chunk := openAIStreamChunk{
				Model: model,
				Choices: []openAIStreamChoice{{
					Error: &openAIStreamError{Code: event.ErrorCode, Message: event.Message},
				}},
			}
			if err := writeSSEData(&buf, chunk); err != nil {
				return nil, err
			}
		case meta.ChatEventUsage:
			if event.Usage == nil {
				continue
			}
			chunk := openAIStreamChunk{
				Model: model,
				Usage: &openAIUsage{
					PromptTokens:     event.Usage.InputTokens,
					CompletionTokens: event.Usage.OutputTokens,
					TotalTokens:      event.Usage.TotalTokens,
				},
			}
			if err := writeSSEData(&buf, chunk); err != nil {
				return nil, err
			}
		case meta.ChatEventEnd:
			buf.WriteString("data: [DONE]\n\n")
		}
	}
	return buf.Bytes(), nil
}

// RequiredChatFeatures extracts required features from a chat request body.
func RequiredChatFeatures(body []byte) ([]string, error) {
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		return nil, err
	}
	features := []string{"messages"}
	if tools, ok := object["tools"].([]any); ok && len(tools) > 0 {
		features = append(features, "tools", "tool_stream")
	}
	if n, ok := object["n"].(float64); ok && n > 1 {
		features = append(features, "multi_output")
	}
	if stream, _ := object["stream"].(bool); stream {
		features = append(features, "sse")
	}
	return features, nil
}

// RejectUnconvertibleFeatures fails closed when a required feature is missing
// from the supported set.
func RejectUnconvertibleFeatures(required, supported []string) error {
	set := make(map[string]struct{}, len(supported))
	for _, s := range supported {
		set[s] = struct{}{}
	}
	for _, feature := range required {
		if _, ok := set[feature]; !ok {
			return fmt.Errorf("unconvertible required feature %q; reject before send", feature)
		}
	}
	return nil
}

type openAIStreamChunk struct {
	Model   string               `json:"model,omitempty"`
	Choices []openAIStreamChoice `json:"choices,omitempty"`
	Usage   *openAIUsage         `json:"usage,omitempty"`
}

type openAIStreamChoice struct {
	Delta        openAIStreamDelta  `json:"delta"`
	FinishReason string             `json:"finish_reason,omitempty"`
	Error        *openAIStreamError `json:"error,omitempty"`
}

type openAIStreamDelta struct {
	Content   string           `json:"content,omitempty"`
	ToolCalls []openAIToolCall `json:"tool_calls,omitempty"`
}

type openAIToolCall struct {
	Index    int            `json:"index"`
	ID       string         `json:"id,omitempty"`
	Type     string         `json:"type,omitempty"`
	Function openAIFunction `json:"function"`
}

type openAIFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type openAIStreamError struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

type openAIUsage struct {
	PromptTokens     *int64 `json:"prompt_tokens,omitempty"`
	CompletionTokens *int64 `json:"completion_tokens,omitempty"`
	TotalTokens      *int64 `json:"total_tokens,omitempty"`
}

func writeSSEData(buf *bytes.Buffer, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	buf.WriteString("data: ")
	buf.Write(encoded)
	buf.WriteString("\n\n")
	return nil
}

// PreserveEmbeddingOrder copies embedding vectors sorted by their index field.
func PreserveEmbeddingOrder(data []byte) ([]byte, error) {
	var response struct {
		Object string            `json:"object"`
		Data   []json.RawMessage `json:"data"`
		Model  string            `json:"model"`
		Usage  json.RawMessage   `json:"usage"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, err
	}
	type item struct {
		Index int
		Raw   json.RawMessage
	}
	items := make([]item, 0, len(response.Data))
	for _, raw := range response.Data {
		var indexed struct {
			Index int `json:"index"`
		}
		if err := json.Unmarshal(raw, &indexed); err != nil {
			return nil, err
		}
		items = append(items, item{Index: indexed.Index, Raw: raw})
	}
	for i := 0; i < len(items); i++ {
		for j := i + 1; j < len(items); j++ {
			if items[j].Index < items[i].Index {
				items[i], items[j] = items[j], items[i]
			}
		}
	}
	ordered := make([]json.RawMessage, len(items))
	for i, it := range items {
		if it.Index != i {
			return nil, fmt.Errorf("embedding index gap at %d (got %d)", i, it.Index)
		}
		ordered[i] = it.Raw
	}
	response.Data = ordered
	return json.Marshal(response)
}

// PreserveRerankIndexes ensures result indexes refer to the original documents.
func PreserveRerankIndexes(data []byte, documentCount int) ([]byte, error) {
	var response struct {
		Results []struct {
			Index          int             `json:"index"`
			RelevanceScore float64         `json:"relevance_score"`
			Document       json.RawMessage `json:"document,omitempty"`
		} `json:"results"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, err
	}
	for _, result := range response.Results {
		if result.Index < 0 || result.Index >= documentCount {
			return nil, fmt.Errorf("rerank index %d out of range [0,%d)", result.Index, documentCount)
		}
	}
	return data, nil
}

// FormatIndex is a tiny helper for stable golden assertions.
func FormatIndex(index int) string {
	return strconv.Itoa(index)
}

func clampToInt32(v int) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < math.MinInt32 {
		return math.MinInt32
	}
	return int32(v)
}
