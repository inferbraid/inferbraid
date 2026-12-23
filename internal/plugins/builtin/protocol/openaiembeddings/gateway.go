package openaiembeddings

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/nativejson"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

// BatchSize limits the initial gateway surface to text and float vectors.
func BatchSize(body []byte) (int, error) {
	var req struct {
		Input  json.RawMessage `json:"input"`
		Stream bool            `json:"stream"`
		Format string          `json:"encoding_format"`
	}
	invalid := errors.New("expected non-empty text input and non-streaming float output")
	if !nativejson.Valid(body, "model input stream encoding_format dimensions") || json.Unmarshal(body, &req) != nil || req.Stream || (req.Format != "" && req.Format != "float") {
		return 0, invalid
	}
	var single string
	if json.Unmarshal(req.Input, &single) == nil && strings.TrimSpace(single) != "" {
		return 1, nil
	}
	var batch []string
	if json.Unmarshal(req.Input, &batch) != nil || len(batch) == 0 {
		return 0, invalid
	}
	for _, text := range batch {
		if strings.TrimSpace(text) == "" {
			return 0, invalid
		}
	}
	return len(batch), nil
}

// OrderResponse checks cardinality and places each vector directly at its input index.
func OrderResponse(raw []byte, count int, model string) ([]byte, error) {
	var object map[string]json.RawMessage
	var data []json.RawMessage
	if !nativejson.Valid(raw, "model data index embedding usage prompt_tokens total_tokens error") || json.Unmarshal(raw, &object) != nil || json.Unmarshal(object["data"], &data) != nil || object["error"] != nil || len(data) != count || count < 1 {
		return nil, errors.New("invalid embeddings batch size")
	}
	ordered := make([]json.RawMessage, count)
	width := 0
	for _, item := range data {
		var v struct {
			Index     *int       `json:"index"`
			Embedding []*float64 `json:"embedding"`
		}
		if json.Unmarshal(item, &v) != nil || v.Index == nil || *v.Index < 0 || *v.Index >= count || ordered[*v.Index] != nil || len(v.Embedding) == 0 || (width != 0 && width != len(v.Embedding)) {
			return nil, errors.New("invalid embedding index or vector")
		}
		for _, n := range v.Embedding {
			if n == nil {
				return nil, errors.New("null embedding value")
			}
		}
		width = len(v.Embedding)
		ordered[*v.Index] = item
	}
	object["model"], _ = json.Marshal(model)
	object["data"], _ = json.Marshal(ordered)
	return json.Marshal(object)
}

// Usage preserves absent counts and does not synthesize output tokens.
func Usage(raw []byte) meta.Usage {
	var response struct {
		Usage struct {
			Input *int64 `json:"prompt_tokens"`
			Total *int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	u := meta.Usage{Availability: meta.UsageMissing, Semantics: "cumulative"}
	if json.Unmarshal(raw, &response) != nil {
		return u
	}
	if n := response.Usage.Input; n != nil && *n >= 0 {
		u.InputTokens = n
	}
	if n := response.Usage.Total; n != nil && *n >= 0 {
		u.TotalTokens = n
	}
	if u.InputTokens != nil && u.TotalTokens != nil {
		u.Availability = meta.UsageReported
	} else if u.InputTokens != nil || u.TotalTokens != nil {
		u.Availability = meta.UsagePartial
	}
	return u
}
