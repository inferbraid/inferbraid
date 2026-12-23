package anthropicmessages

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/nativejson"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

// NativeCapabilities validates the supported Messages surface without converting content blocks.
func NativeCapabilities(body []byte, headers http.Header) ([]string, error) {
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		MaxTokens int `json:"max_tokens"`
		Tools     []struct {
			Name   string         `json:"name"`
			Schema map[string]any `json:"input_schema"`
		} `json:"tools"`
		ToolChoice   json.RawMessage `json:"tool_choice"`
		Stream       bool            `json:"stream"`
		OutputConfig *struct {
			Format *struct {
				Type   string         `json:"type"`
				Schema map[string]any `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
		N              json.RawMessage `json:"n"`
		ResponseFormat json.RawMessage `json:"response_format"`
	}
	invalid := errors.New("unsupported messages request")
	if !nativejson.Valid(body, "model messages role content type text input id name tool_use_id tools input_schema tool_choice max_tokens stream output_config format schema n response_format") || len(headers.Values("Anthropic-Version")) != 1 || headers.Get("Anthropic-Version") != "2023-06-01" || headers.Get("Anthropic-Beta") != "" || json.Unmarshal(body, &req) != nil || req.MaxTokens <= 0 || len(req.Messages) == 0 || req.N != nil || req.ResponseFormat != nil {
		return nil, invalid
	}
	hasTools := len(req.Tools) > 0 || req.ToolChoice != nil
	for _, tool := range req.Tools {
		if strings.TrimSpace(tool.Name) == "" || tool.Schema == nil {
			return nil, invalid
		}
	}
	for _, m := range req.Messages {
		if len(m.Content) > 0 && m.Content[0] != '"' {
			tools, ok := blocks(m.Content, m.Role)
			if !ok {
				return nil, invalid
			}
			hasTools = hasTools || tools
		}
		if (m.Role != "user" && m.Role != "assistant") || len(m.Content) == 0 || (m.Content[0] != '"' && m.Content[0] != '[') {
			return nil, invalid
		}
	}
	var caps []string
	if req.Stream {
		caps = append(caps, "streaming")
	}
	if hasTools {
		caps = append(caps, "tools")
		if req.Stream {
			caps = append(caps, "tool_stream")
		}
	}
	if req.OutputConfig != nil {
		if req.OutputConfig.Format == nil {
			return nil, invalid
		}
		if req.OutputConfig.Format.Type != "json_schema" || req.OutputConfig.Format.Schema == nil {
			return nil, invalid
		}
		caps = append(caps, "structured_output")
	}
	return caps, nil
}

func blocks(raw []byte, role string) (tools, ok bool) {
	var items []struct {
		Type  string         `json:"type"`
		Text  *string        `json:"text"`
		ID    string         `json:"id"`
		Name  string         `json:"name"`
		Input map[string]any `json:"input"`
		Ref   string         `json:"tool_use_id"`
	}
	if json.Unmarshal(raw, &items) != nil || len(items) == 0 {
		return false, false
	}
	for _, b := range items {
		switch b.Type {
		case "text":
			if b.Text == nil {
				return false, false
			}
		case "tool_use":
			if role != "assistant" || b.ID == "" || b.Name == "" || b.Input == nil {
				return false, false
			}
			tools = true
		case "tool_result":
			if role != "user" || b.Ref == "" {
				return false, false
			}
			tools = true
		default:
			return false, false
		}
	}
	return tools, true
}

var errInvalidResponse = errors.New("invalid Messages response")

// ValidateResponse checks the message envelope before downstream commitment.
func ValidateResponse(raw []byte) ([]byte, error) {
	var m struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
		Error   any             `json:"error"`
	}
	if !nativejson.Valid(raw, "type content error text input id name usage input_tokens output_tokens") || json.Unmarshal(raw, &m) != nil || m.Type != "message" || m.Error != nil {
		return nil, errInvalidResponse
	}
	if _, ok := blocks(m.Content, "assistant"); !ok {
		return nil, errInvalidResponse
	}
	return raw, nil
}

// NewStream tracks message boundaries independently for each attempt.
func NewStream() *nativejson.Stream {
	started, open := false, false
	index := 0
	return &nativejson.Stream{NoTotal: true, Parse: func(data []byte) (meta.Usage, bool) { return meta.ParseAnthropicMessagesUsage(data, false) }, Check: func(data []byte) (bool, error) {
		var e struct {
			Type    string         `json:"type"`
			Message map[string]any `json:"message"`
			Delta   map[string]any `json:"delta"`
			Block   map[string]any `json:"content_block"`
			Index   *int           `json:"index"`
			Error   any            `json:"error"`
		}
		if !nativejson.Valid(data, "type message delta content_block index error usage input_tokens output_tokens") || json.Unmarshal(data, &e) != nil || e.Error != nil {
			return false, errInvalidResponse
		}
		match := e.Index != nil && *e.Index == index
		switch {
		case e.Type == "ping":
		case e.Type == "message_start" && !started && e.Message != nil:
			started = true
		case !started:
			return false, errInvalidResponse
		case e.Type == "content_block_start" && !open && match && e.Block["type"] != nil:
			open = true
		case e.Type == "content_block_delta" && open && match && e.Delta["type"] != nil:
		case e.Type == "content_block_stop" && open && match:
			open = false
			index++
		case e.Type == "message_delta" && !open && e.Delta != nil:
		case e.Type == "message_stop" && !open:
			return true, nil
		default:
			return false, errInvalidResponse
		}
		return false, nil
	}}
}
