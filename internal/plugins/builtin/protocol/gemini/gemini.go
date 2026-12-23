// Package gemini supports native inline text generation against compatible backends.
package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/nativejson"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Operation is shared by JSON and SSE generation.
const Operation = "gemini.generateContent"
const prefix = "/v1beta/models/"

var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// ParsePath extracts a single model segment and a supported generation action.
func ParsePath(path string) (model string, stream, ok bool) {
	rest, found := strings.CutPrefix(path, prefix)
	model, action, split := strings.Cut(rest, ":")
	return model, action == "streamGenerateContent", found && split && modelName.MatchString(model) && (action == "generateContent" || action == "streamGenerateContent")
}

// Target replaces only the model and never accepts user-supplied query credentials.
func Target(path, upstream string) (string, error) {
	model, stream, ok := ParsePath(path)
	if upstream != "" {
		model = upstream
	}
	if !ok || !modelName.MatchString(model) {
		return "", errors.New("invalid generation path")
	}
	action := "generateContent"
	if stream {
		action = "streamGenerateContent"
	}
	return prefix + model + ":" + action, nil
}

type Factory struct{}

func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{Name: "gemini", Version: "builtin", Category: plugin.CategoryProtocol, Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageDecode, plugin.StageEncodeUpstream}, Capabilities: []string{"gemini.v1", "http.json", "http.sse"}, ConfigSchema: `{"type":"object","additionalProperties":false}`}
}
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	var fields map[string]json.RawMessage
	if len(raw) > 0 && (json.Unmarshal(raw, &fields) != nil || len(fields) > 0) {
		return nil, errors.New("unsupported Gemini configuration")
	}
	return instance{}, nil
}

type instance struct{}

func (instance) Close(context.Context) error { return nil }
func (instance) Decode(_ context.Context, body []byte) (meta.RequestMeta, error) {
	return meta.RequestMeta{OperationID: Operation}, Validate(body)
}
func (instance) EncodeUpstream(_ context.Context, in plugin.ExecuteInput) (body []byte, headers map[string]string, err error) {
	if err := Validate(in.Body); err != nil {
		return nil, nil, err
	}
	return in.Body, map[string]string{"Content-Type": "application/json"}, nil
}

// Validate restricts requests to nonempty inline text without state or media references.
func Validate(body []byte) error {
	var request struct {
		Contents []struct {
			Role  string `json:"role"`
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"contents"`
	}
	invalid := errors.New("expected inline Gemini text")
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if !nativejson.Valid(body, "contents role parts text") || dec.Decode(&request) != nil || len(request.Contents) == 0 {
		return invalid
	}
	for _, message := range request.Contents {
		if len(message.Parts) == 0 || (message.Role != "" && message.Role != "user" && message.Role != "model") {
			return invalid
		}
		for _, part := range message.Parts {
			if strings.TrimSpace(part.Text) == "" {
				return invalid
			}
		}
	}
	return nil
}

// Usage retains the latest reported cumulative counts without estimating totals.
func Usage(body []byte, stream bool) meta.Usage {
	u := meta.Usage{Availability: meta.UsageMissing}
	fold := func(raw []byte) {
		var response struct {
			Usage *struct {
				Input  *int64 `json:"promptTokenCount"`
				Output *int64 `json:"candidatesTokenCount"`
				Total  *int64 `json:"totalTokenCount"`
			} `json:"usageMetadata"`
		}
		if json.Unmarshal(raw, &response) != nil || response.Usage == nil {
			return
		}
		counts := response.Usage
		if counts.Input != nil && *counts.Input >= 0 {
			u.InputTokens = counts.Input
		}
		if counts.Output != nil && *counts.Output >= 0 {
			u.OutputTokens = counts.Output
		}
		if counts.Total != nil && *counts.Total >= 0 {
			u.TotalTokens = counts.Total
		}
	}
	if stream {
		for data := range meta.SSEData(body) {
			fold(data)
		}
	} else {
		fold(body)
	}
	if u.InputTokens != nil || u.OutputTokens != nil || u.TotalTokens != nil {
		u.Availability = meta.UsagePartial
		u.Semantics = "cumulative"
	}
	if u.InputTokens != nil && u.OutputTokens != nil && u.TotalTokens != nil {
		u.Availability = meta.UsageReported
	}
	return u
}

var errInvalidResponse = errors.New("invalid Gemini generation response")

// check accepts a blocked prompt without candidates and usage-only stream events.
func check(raw []byte) (bool, error) {
	var r struct {
		Error    any `json:"error"`
		Feedback struct {
			Reason string `json:"blockReason"`
		} `json:"promptFeedback"`
		Metadata   map[string]any `json:"usageMetadata"`
		Candidates []struct {
			Finish  string `json:"finishReason"`
			Content struct {
				Parts []struct {
					Text *string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if !nativejson.Valid(raw, "error promptFeedback blockReason candidates finishReason content parts text usageMetadata promptTokenCount candidatesTokenCount totalTokenCount") || json.Unmarshal(raw, &r) != nil || r.Error != nil {
		return false, errInvalidResponse
	}
	if len(r.Candidates) == 0 {
		switch r.Feedback.Reason {
		case "SAFETY", "OTHER", "BLOCKLIST", "PROHIBITED_CONTENT", "IMAGE_SAFETY", "MODEL_ARMOR":
			return true, nil
		case "":
			if len(r.Metadata) > 0 {
				return false, nil
			}
		}
		return false, errInvalidResponse
	}
	if len(r.Candidates) != 1 || r.Feedback.Reason != "" {
		return false, errInvalidResponse
	}
	candidate := r.Candidates[0]
	for _, p := range candidate.Content.Parts {
		if p.Text == nil {
			return false, errInvalidResponse
		}
	}
	switch candidate.Finish {
	case "STOP", "MAX_TOKENS", "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "LANGUAGE", "IMAGE_SAFETY", "MODEL_ARMOR":
		return true, nil
	case "", "FINISH_REASON_UNSPECIFIED":
		if len(candidate.Content.Parts) > 0 {
			return false, nil
		}
	}
	return false, errInvalidResponse
}

// ValidateResponse rejects nonterminal JSON before commitment.
func ValidateResponse(raw []byte) ([]byte, error) {
	if terminal, err := check(raw); err != nil || !terminal {
		return nil, errInvalidResponse
	}
	return raw, nil
}

// NewStream validates a single inline generation.
func NewStream() *nativejson.Stream {
	var final meta.Usage
	trailerSeen := false
	return &nativejson.Stream{
		Check: func(data []byte) (bool, error) {
			terminal, err := check(data)
			if terminal {
				final = Usage(data, false)
			}
			return terminal, err
		},
		Trailer: func(data []byte) bool {
			var fields map[string]json.RawMessage
			if trailerSeen || json.Unmarshal(data, &fields) != nil || len(fields) != 1 || fields["usageMetadata"] == nil {
				return false
			}
			u := Usage(data, false)
			if u.Availability == meta.UsageMissing || conflicting(final.InputTokens, u.InputTokens) || conflicting(final.OutputTokens, u.OutputTokens) || conflicting(final.TotalTokens, u.TotalTokens) {
				return false
			}
			trailerSeen = true
			return true
		},
		Parse: func(data []byte) (meta.Usage, bool) {
			u := Usage(data, false)
			return u, u.Availability != meta.UsageMissing
		}}
}

func conflicting(a, b *int64) bool { return a != nil && b != nil && *a != *b }
