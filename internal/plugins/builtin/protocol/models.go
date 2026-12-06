package protocol

import (
	"encoding/json"
	"slices"
	"time"
)

// ModelInfo is one externally visible model alias from the effective plan.
type ModelInfo struct {
	ID      string `json:"id"`
	Object  string `json:"object,omitempty"`
	OwnedBy string `json:"owned_by,omitempty"`
	Created int64  `json:"created,omitempty"`
}

// ModelsListRequest is the host view for GET /v1/models encoding.
// AllowedModels follows Auth semantics: nil = no extra restriction; empty =
// grant no models. The catalog must come from the effective authorized
// snapshot — never from an upstream /models fetch.
type ModelsListRequest struct {
	Catalog       []ModelInfo
	AllowedModels *[]string
	Created       int64 // unix seconds; zero uses a fixed test-friendly epoch
}

// FilterVisibleModels applies authorization visibility without upstream fetch.
func FilterVisibleModels(catalog []ModelInfo, allowed *[]string) []ModelInfo {
	if allowed == nil {
		out := make([]ModelInfo, len(catalog))
		copy(out, catalog)
		return out
	}
	if len(*allowed) == 0 {
		return nil
	}
	out := make([]ModelInfo, 0, len(catalog))
	for _, model := range catalog {
		if slices.Contains(*allowed, model.ID) {
			out = append(out, model)
		}
	}
	return out
}

// EncodeModelsList renders an OpenAI-compatible models list JSON body.
// UpstreamFetch is always false: callers must not dial an upstream for this.
func EncodeModelsList(req ModelsListRequest) (body []byte, upstreamFetch bool, err error) {
	visible := FilterVisibleModels(req.Catalog, req.AllowedModels)
	created := req.Created
	if created == 0 {
		created = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	}
	type wireModel struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		OwnedBy string `json:"owned_by"`
		Created int64  `json:"created"`
	}
	data := make([]wireModel, 0, len(visible))
	for _, model := range visible {
		object := model.Object
		if object == "" {
			object = "model"
		}
		ownedBy := model.OwnedBy
		if ownedBy == "" {
			ownedBy = "inferbraid"
		}
		c := model.Created
		if c == 0 {
			c = created
		}
		data = append(data, wireModel{
			ID:      model.ID,
			Object:  object,
			OwnedBy: ownedBy,
			Created: c,
		})
	}
	body, err = json.Marshal(map[string]any{
		"object": "list",
		"data":   data,
	})
	return body, false, err
}
