package openaireponses

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/nativejson"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

type definition struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Strict      *bool  `json:"strict"`
}

// StatelessCapabilities limits published Responses calls to inline text without storage.
func StatelessCapabilities(body []byte) ([]string, error) {
	var req struct {
		Model        string   `json:"model"`
		Instructions string   `json:"instructions"`
		Max          *int     `json:"max_output_tokens"`
		Temperature  *float64 `json:"temperature"`
		Store        *bool    `json:"store"`
		Input        string   `json:"input"`
		Stream       bool     `json:"stream"`
		Background   bool     `json:"background"`
		Tools        []struct {
			definition
			Parameters map[string]any `json:"parameters"`
		} `json:"tools"`
		Text *struct {
			Format struct {
				definition
				Schema map[string]any `json:"schema"`
			} `json:"format"`
		} `json:"text"`
	}
	invalid := errors.New("expected inline text and store=false")
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if !nativejson.Valid(body, "model instructions max_output_tokens temperature store input stream background tools type name description strict parameters text format schema") || dec.Decode(&req) != nil || req.Store == nil || *req.Store || req.Background || strings.TrimSpace(req.Input) == "" {
		return nil, invalid
	}
	var caps []string
	if req.Stream {
		caps = append(caps, "streaming")
	}
	for _, tool := range req.Tools {
		if tool.Type != "function" || strings.TrimSpace(tool.Name) == "" || tool.Parameters == nil {
			return nil, invalid
		}
	}
	if len(req.Tools) > 0 {
		caps = append(caps, "tools")
		if req.Stream {
			caps = append(caps, "tool_stream")
		}
	}
	if req.Text != nil {
		f := req.Text.Format
		switch f.Type {
		case "text", "json_object":
			if f.Schema != nil || f.Strict != nil || f.Name != "" || f.Description != "" {
				return nil, invalid
			}
			if f.Type == "json_object" {
				caps = append(caps, "structured_output")
			}
		case "json_schema":
			if strings.TrimSpace(f.Name) == "" || f.Schema == nil {
				return nil, invalid
			}
			caps = append(caps, "structured_output")
		default:
			return nil, invalid
		}
	}
	return caps, nil
}

// ErrIncomplete marks an upstream generation that ended without a complete output.
var ErrIncomplete = errors.New("incomplete Responses output")

var errInvalidResponse = errors.New("invalid Responses result")

// ValidateResponse requires a successful terminal object, including for SSE.
func ValidateResponse(raw []byte) ([]byte, error) {
	var r struct {
		Object     string `json:"object"`
		Status     string `json:"status"`
		Error      any    `json:"error"`
		Incomplete any    `json:"incomplete_details"`
		Output     []struct {
			Type string `json:"type"`
		} `json:"output"`
	}
	if !nativejson.Valid(raw, "object status error incomplete_details output type usage input_tokens output_tokens total_tokens") || json.Unmarshal(raw, &r) != nil || r.Object != "response" {
		return nil, errInvalidResponse
	}
	if r.Status == "incomplete" {
		return nil, ErrIncomplete
	}
	if r.Status != "completed" || r.Error != nil || r.Incomplete != nil || r.Output == nil {
		return nil, errInvalidResponse
	}
	for _, item := range r.Output {
		if item.Type == "" {
			return nil, errInvalidResponse
		}
	}
	return raw, nil
}

// NewStream accepts only native events and requires response.completed.
func NewStream() *nativejson.Stream {
	return &nativejson.Stream{Parse: func(data []byte) (meta.Usage, bool) { return meta.ParseOpenAIResponsesUsage(data, false) }, Check: func(data []byte) (bool, error) {
		var e struct {
			Type     string          `json:"type"`
			Response json.RawMessage `json:"response"`
			Error    any             `json:"error"`
			Delta    *string         `json:"delta"`
		}
		if !nativejson.Valid(data, "type response error delta status usage input_tokens output_tokens total_tokens") || json.Unmarshal(data, &e) != nil || e.Error != nil {
			return false, errInvalidResponse
		}
		switch e.Type {
		case "response.incomplete":
			return false, ErrIncomplete
		case "response.completed":
			_, err := ValidateResponse(e.Response)
			return err == nil, err
		case "response.created", "response.in_progress":
			var r struct {
				Status string `json:"status"`
			}
			if json.Unmarshal(e.Response, &r) == nil && r.Status == "in_progress" {
				return false, nil
			}
		case "response.output_text.delta", "response.function_call_arguments.delta", "response.refusal.delta":
			if e.Delta != nil {
				return false, nil
			}
		case "response.output_item.added", "response.output_item.done", "response.content_part.added", "response.content_part.done", "response.output_text.done", "response.function_call_arguments.done", "response.refusal.done", "response.output_text.annotation.added":
			return false, nil
		}
		return false, errInvalidResponse
	}}
}
