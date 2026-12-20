package anthropicmessages

import (
	"encoding/json"
	"errors"
	"net/http"
)

// NativeCapabilities validates the supported Messages surface without converting content blocks.
func NativeCapabilities(body []byte, headers http.Header) ([]string, error) {
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		MaxTokens    int               `json:"max_tokens"`
		Tools        []json.RawMessage `json:"tools"`
		ToolChoice   json.RawMessage   `json:"tool_choice"`
		Stream       bool              `json:"stream"`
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
	if len(headers.Values("Anthropic-Version")) != 1 || headers.Get("Anthropic-Version") != "2023-06-01" || headers.Get("Anthropic-Beta") != "" || json.Unmarshal(body, &req) != nil || req.MaxTokens <= 0 || len(req.Messages) == 0 || req.N != nil || req.ResponseFormat != nil {
		return nil, invalid
	}
	for _, m := range req.Messages {
		if (m.Role != "user" && m.Role != "assistant") || len(m.Content) == 0 || (m.Content[0] != '"' && m.Content[0] != '[') {
			return nil, invalid
		}
	}
	var caps []string
	if req.Stream {
		caps = append(caps, "streaming")
	}
	if len(req.Tools) > 0 || req.ToolChoice != nil {
		caps = append(caps, "tools")
		if req.Stream {
			caps = append(caps, "tool_stream")
		}
	}
	if req.OutputConfig != nil && req.OutputConfig.Format != nil {
		if req.OutputConfig.Format.Type != "json_schema" || req.OutputConfig.Format.Schema == nil {
			return nil, invalid
		}
		caps = append(caps, "structured_output")
	}
	return caps, nil
}
