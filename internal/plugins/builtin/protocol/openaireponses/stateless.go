package openaireponses

import (
	"encoding/json"
	"errors"
	"strings"
)

// StatelessCapabilities limits published Responses calls to inline text without storage.
func StatelessCapabilities(body []byte) ([]string, error) {
	var req struct {
		Store      *bool  `json:"store"`
		Input      string `json:"input"`
		Stream     bool   `json:"stream"`
		Background bool   `json:"background"`
		Tools      []struct {
			Type string `json:"type"`
		} `json:"tools"`
		Text *struct {
			Format struct {
				Type string `json:"type"`
			} `json:"format"`
		} `json:"text"`
	}
	invalid := errors.New("expected inline text and store=false")
	if json.Unmarshal(body, &req) != nil || req.Store == nil || *req.Store || req.Background || strings.TrimSpace(req.Input) == "" {
		return nil, invalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return nil, invalid
	}
	for key := range fields {
		switch key {
		case "model", "input", "store", "stream", "background", "instructions", "max_output_tokens", "temperature", "tools", "text":
		default:
			return nil, invalid
		}
	}
	var caps []string
	if req.Stream {
		caps = append(caps, "streaming")
	}
	for _, tool := range req.Tools {
		if tool.Type != "function" {
			return nil, invalid
		}
	}
	if len(req.Tools) > 0 {
		caps = append(caps, "tools")
		if req.Stream {
			caps = append(caps, "tool_stream")
		}
	}
	if req.Text != nil && req.Text.Format.Type == "json_schema" {
		caps = append(caps, "structured_output")
	}
	return caps, nil
}
