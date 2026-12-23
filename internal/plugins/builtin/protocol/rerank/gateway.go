package rerank

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/nativejson"
)

// ResponseValidator captures request-local cardinality without retaining document text.
func ResponseValidator(body []byte) (func([]byte) ([]byte, error), error) {
	var req struct {
		Query     string   `json:"query"`
		Documents []string `json:"documents"`
		Top       *int     `json:"top_n"`
		Stream    bool     `json:"stream"`
	}
	invalid := errors.New("invalid text rerank request")
	if !nativejson.Valid(body, "model query documents top_n stream") || json.Unmarshal(body, &req) != nil || req.Stream || len(req.Documents) == 0 || strings.TrimSpace(req.Query) == "" {
		return nil, invalid
	}
	for _, doc := range req.Documents {
		if strings.TrimSpace(doc) == "" {
			return nil, invalid
		}
	}
	count := len(req.Documents)
	limit := count
	if req.Top != nil {
		limit = *req.Top
	}
	if limit < 1 || limit > count {
		return nil, invalid
	}
	return func(raw []byte) ([]byte, error) {
		var result struct {
			Error   any `json:"error"`
			Results []struct {
				Index *int     `json:"index"`
				Score *float64 `json:"relevance_score"`
			} `json:"results"`
		}
		if !nativejson.Valid(raw, "results index relevance_score error") || json.Unmarshal(raw, &result) != nil || result.Error != nil || len(result.Results) != limit {
			return nil, errors.New("invalid rerank result count")
		}
		seen := make(map[int]bool, limit)
		for _, item := range result.Results {
			if item.Index == nil || item.Score == nil || *item.Index < 0 || *item.Index >= count || seen[*item.Index] {
				return nil, errors.New("invalid rerank index or score")
			}
			seen[*item.Index] = true
		}
		return raw, nil
	}, nil
}
