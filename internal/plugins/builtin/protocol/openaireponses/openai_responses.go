// Package openaireponses implements the OpenAI Responses protocol adapter.
package openaireponses

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const defaultMaxJSONBytes = 1 << 20

// Factory registers openai-responses@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "openai-responses",
		Version:  "builtin",
		Category: plugin.CategoryProtocol,
		Runtime:  plugin.RuntimeBuiltin,
		Stages: []string{
			plugin.StageIdentify,
			plugin.StageDecode,
			plugin.StageEncode,
			plugin.StageEncodeUpstream,
			plugin.StageDecodeUpstream,
		},
		Capabilities: []string{"responses.stateless.v1", "responses.v1", "http.json", "http.sse"},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"maxJSONBytes":{"type":"integer","minimum":1},
				"stateDomain":{"type":"string"}
			},
			"additionalProperties":false
		}`,
	}
}

// Operations implements protocol.Declarer.
func (Factory) Operations() protocol.AdapterDecl {
	return protocol.AdapterDecl{
		Name:    "openai-responses",
		Version: "builtin",
		Operations: []protocol.OperationDecl{{
			ID:               "openai.responses",
			Version:          "1",
			Roles:            []string{protocol.RoleEntry, protocol.RoleUpstream},
			Method:           "POST",
			Path:             "/v1/responses",
			ContentTypes:     []string{"application/json"},
			StreamModes:      []string{"json", "sse"},
			Family:           "responses.v1",
			FamilyVersion:    "1",
			Directions:       []string{protocol.DirectionSameProtocol},
			RequiredFeatures: []string{"input"},
			OptionalFeatures: []string{"previous_response_id", "sse"},
			StateScope:       "shared_domain",
			UsageSource:      "upstream_tokens",
			UsageFields:      []string{"input_tokens", "output_tokens", "total_tokens"},
			Termination:      []string{"completed", "failed", "cancelled"},
		}},
	}
}

type config struct {
	MaxJSONBytes int    `json:"maxJSONBytes"`
	StateDomain  string `json:"stateDomain"`
}

type instance struct {
	cfg   config
	store protocol.StateStore
}

type responsesRequest struct {
	Model              string `json:"model"`
	Stream             bool   `json:"stream"`
	PreviousResponseID string `json:"previous_response_id"`
}

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{MaxJSONBytes: defaultMaxJSONBytes, StateDomain: "responses"}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid openai-responses config", err)
		}
	}
	if cfg.MaxJSONBytes <= 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "maxJSONBytes must be positive")
	}
	return &instance{cfg: cfg}, nil
}

// WithStateStore injects an explicit store before the adapter is used.
func (i *instance) WithStateStore(store protocol.StateStore) {
	i.store = store
}

func (*instance) Close(context.Context) error { return nil }

func (i *instance) Operations() protocol.AdapterDecl { return Factory{}.Operations() }

func (*instance) Identify(_ context.Context, method, path string) (string, error) {
	if method == "POST" && (path == "/v1/responses" || path == "v1/responses") {
		return "openai.responses", nil
	}
	return "", plugin.NewError(plugin.KindBusinessReject, "unsupported", "not openai responses")
}

func (i *instance) Decode(_ context.Context, body []byte) (meta.RequestMeta, error) {
	if err := i.checkSize(body); err != nil {
		return meta.RequestMeta{}, err
	}
	var req responsesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid responses body", err)
	}
	if req.Model == "" {
		return meta.RequestMeta{}, plugin.NewError(plugin.KindBusinessReject, "missing_model", "model is required")
	}
	mode := "json"
	if req.Stream {
		mode = "sse"
	}
	ext := map[string]any{
		"protocol":   "openai-responses",
		"wireFormat": mode,
	}
	if req.PreviousResponseID != "" {
		ext["previousResponseId"] = req.PreviousResponseID
		ext["stateConstraint"] = true
	}
	return meta.RequestMeta{
		OperationID:  "openai.responses",
		RouteKey:     req.Model,
		ResponseMode: mode,
		RequiredCaps: []string{"responses.v1"},
		Extensions:   ext,
	}, nil
}

// ValidateInputState validates opaque input refs before schedule.
// On failure UpstreamIntent is false — zero upstream dial/delivery.
func (i *instance) ValidateInputState(ctx context.Context, body []byte, caller protocol.AuthScope) protocol.StateDecision {
	var req responsesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return protocol.StateDecision{Reason: "bad_json"}
	}
	if req.PreviousResponseID == "" {
		return protocol.StateDecision{OK: true, UpstreamIntent: true, Reason: "no_input_state"}
	}
	if caller.Domain == "" {
		caller.Domain = i.cfg.StateDomain
	}
	ref := protocol.StateRef{
		OpaqueID:   req.PreviousResponseID,
		Domain:     i.cfg.StateDomain,
		OwnerID:    "pending",
		Generation: "pending",
		AuthScope:  caller,
	}
	if store := i.store; store != nil {
		if resolved, err := store.Resolve(ctx, req.PreviousResponseID); err == nil {
			ref = resolved
		}
	}
	return protocol.ValidateInputRef(ctx, i.store, ref, caller)
}

// PrepareOutputDelivery registers ownership before the first client write of a
// response id. Registration failure forbids delivery.
func (i *instance) PrepareOutputDelivery(ctx context.Context, responseID, ownerID, generation string, caller protocol.AuthScope, expiresAt time.Time) protocol.StateDecision {
	ref := protocol.StateRef{
		OpaqueID:   responseID,
		Domain:     i.cfg.StateDomain,
		OwnerID:    ownerID,
		Generation: generation,
		ExpiresAt:  expiresAt,
		AuthScope:  caller,
	}
	return protocol.RegisterBeforeDelivery(ctx, i.store, ref)
}

func (i *instance) Encode(_ context.Context, _ int, body []byte) ([]byte, error) {
	if err := i.checkSize(body); err != nil {
		return nil, err
	}
	return body, nil
}

func (i *instance) EncodeUpstream(_ context.Context, in plugin.ExecuteInput) (body []byte, headers map[string]string, err error) {
	if err := i.checkSize(in.Body); err != nil {
		return nil, nil, err
	}
	headers = map[string]string{"Content-Type": "application/json"}
	maps.Copy(headers, in.Headers)
	return in.Body, headers, nil
}

func (i *instance) DecodeUpstream(_ context.Context, _ int, _ map[string]string, body []byte) (meta.RequestMeta, error) {
	if err := i.checkSize(body); err != nil {
		return meta.RequestMeta{}, err
	}
	var response struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input  *int64 `json:"input_tokens"`
			Output *int64 `json:"output_tokens"`
			Total  *int64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindInvalidOutput, "bad_upstream_json", "invalid responses body", err)
	}
	usage := meta.Usage{Availability: meta.UsageMissing, Semantics: "cumulative"}
	if response.Usage != nil {
		usage.InputTokens = response.Usage.Input
		usage.OutputTokens = response.Usage.Output
		usage.TotalTokens = response.Usage.Total
		reported := 0
		for _, field := range []*int64{usage.InputTokens, usage.OutputTokens, usage.TotalTokens} {
			if field != nil {
				reported++
			}
		}
		switch reported {
		case 3:
			usage.Availability = meta.UsageReported
		case 0:
			usage.Availability = meta.UsageMissing
		default:
			usage.Availability = meta.UsagePartial
		}
	}
	return meta.RequestMeta{
		RouteKey: response.Model,
		Extensions: map[string]any{
			"protocol":    "openai-responses",
			"responseId":  response.ID,
			"usage":       usage,
			"usageSource": "upstream",
		},
	}, nil
}

func (i *instance) checkSize(body []byte) error {
	if len(body) > i.cfg.MaxJSONBytes {
		return plugin.NewError(plugin.KindBusinessReject, "json_too_large", "responses JSON exceeds configured limit")
	}
	return nil
}

var _ plugin.Factory = Factory{}
var _ plugin.Identifier = (*instance)(nil)
var _ plugin.Decoder = (*instance)(nil)
var _ plugin.Encoder = (*instance)(nil)
var _ plugin.UpstreamEncoder = (*instance)(nil)
var _ plugin.UpstreamDecoder = (*instance)(nil)
var _ protocol.Declarer = Factory{}
