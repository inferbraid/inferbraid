// Package openaichat implements a minimal OpenAI Chat protocol adapter foundation.
package openaichat

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"strings"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const (
	defaultMaxJSONBytes     = 1 << 20
	defaultMaxSSEEventBytes = 64 << 10
)

// Factory registers openai-chat@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "openai-chat",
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
		Capabilities: []string{"chat.v1", "http.json", "http.sse"},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"maxJSONBytes":{"type":"integer","minimum":1},
				"maxSSEEventBytes":{"type":"integer","minimum":1},
				"modelAliases":{"type":"object"},
				"includeStreamUsage":{"type":"boolean"},
				"usageSemantics":{"type":"string","enum":["cumulative","incremental"]},
				"usageAvailability":{"type":"string","enum":["tokens","not_applicable"]}
			},
			"additionalProperties":false
		}`,
	}
}

type config struct {
	MaxJSONBytes     int `json:"maxJSONBytes"`
	MaxSSEEventBytes int `json:"maxSSEEventBytes"`
	RequestOptions
	UsageSemantics    string `json:"usageSemantics"`
	UsageAvailability string `json:"usageAvailability"`
}

type instance struct {
	cfg            config
	reverseAliases map[string]string
}

type chatRequest struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

// RequestOptions contains the pool's outbound Chat rewrites.
type RequestOptions struct {
	ModelAliases       map[string]string `json:"modelAliases"`
	IncludeStreamUsage bool              `json:"includeStreamUsage"`
}

// Request retains the original fields across pool changes.
type Request struct {
	original []byte
	fields   map[string]json.RawMessage
	Stream   bool
}

// ParseRequest reads the wire mode without requiring a model on passthrough routes.
func ParseRequest(body []byte) (Request, error) {
	req := Request{original: body}
	if err := json.Unmarshal(body, &req.fields); err != nil {
		return Request{}, err
	}
	if req.fields == nil {
		return Request{}, plugin.NewError(plugin.KindBusinessReject, "bad_json", "expected chat request object")
	}
	if raw, ok := req.fields["stream"]; ok {
		if err := json.Unmarshal(raw, &req.Stream); err != nil {
			return Request{}, err
		}
	}
	return req, nil
}

// UpstreamBody applies the explicit pool model before considering aliases.
// The usage option is a default and preserves an explicit client choice.
func (req Request) UpstreamBody(model string, opts RequestOptions) ([]byte, error) {
	if model == "" && len(opts.ModelAliases) > 0 {
		var name string
		if raw := req.fields["model"]; raw != nil {
			if err := json.Unmarshal(raw, &name); err != nil {
				return nil, err
			}
			model = opts.ModelAliases[name]
		}
	}
	var options map[string]json.RawMessage
	if req.Stream && opts.IncludeStreamUsage {
		if raw := req.fields["stream_options"]; raw != nil {
			if err := json.Unmarshal(raw, &options); err != nil {
				return nil, err
			}
		}
		if options == nil {
			options = make(map[string]json.RawMessage)
		}
		if _, explicit := options["include_usage"]; explicit {
			options = nil
		} else {
			options["include_usage"] = json.RawMessage("true")
		}
	}
	if options == nil && model == "" {
		return req.original, nil
	}
	fields := maps.Clone(req.fields)
	if model != "" {
		fields["model"], _ = json.Marshal(model)
	}
	if options != nil {
		encoded, err := json.Marshal(options)
		if err != nil {
			return nil, err
		}
		fields["stream_options"] = encoded
	}
	return json.Marshal(fields)
}

// ValidateResponse accepts a single JSON object, including vendor extensions.
func ValidateResponse(raw []byte) error {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(raw) {
		return plugin.NewError(plugin.KindInvalidOutput, "bad_upstream_json", "expected chat response object")
	}
	return nil
}

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{
		MaxJSONBytes:      defaultMaxJSONBytes,
		MaxSSEEventBytes:  defaultMaxSSEEventBytes,
		UsageSemantics:    "cumulative",
		UsageAvailability: "tokens",
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid openai-chat config", err)
		}
	}
	if cfg.MaxJSONBytes <= 0 || cfg.MaxSSEEventBytes <= 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "openai-chat size limits must be positive")
	}
	if cfg.UsageSemantics != "cumulative" && cfg.UsageSemantics != "incremental" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "usageSemantics must be cumulative or incremental")
	}
	if cfg.UsageAvailability != "tokens" && cfg.UsageAvailability != "not_applicable" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "usageAvailability must be tokens or not_applicable")
	}
	reverse := make(map[string]string, len(cfg.ModelAliases))
	for external, upstream := range cfg.ModelAliases {
		if external == "" || upstream == "" {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "model aliases cannot be empty")
		}
		if previous, exists := reverse[upstream]; exists && previous != external {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "model aliases must be reversible")
		}
		reverse[upstream] = external
	}
	return &instance{cfg: cfg, reverseAliases: reverse}, nil
}

func (*instance) Close(context.Context) error { return nil }

// Identify recognizes OpenAI chat completions and the local models list.
func (*instance) Identify(_ context.Context, method, path string) (string, error) {
	switch {
	case method == "POST" && (path == "/v1/chat/completions" || path == "v1/chat/completions"):
		return "openai.chat", nil
	case method == "GET" && (path == "/v1/models" || path == "v1/models"):
		return "openai.models", nil
	default:
		return "", plugin.NewError(plugin.KindBusinessReject, "unsupported", "not openai chat")
	}
}

// Decode extracts route key and response mode from a Chat JSON body.
func (i *instance) Decode(_ context.Context, body []byte) (meta.RequestMeta, error) {
	if err := i.checkJSONSize(body); err != nil {
		return meta.RequestMeta{}, err
	}
	var req chatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid chat body", err)
	}
	if req.Model == "" {
		return meta.RequestMeta{}, plugin.NewError(plugin.KindBusinessReject, "missing_model", "model is required")
	}
	mode := "json"
	if req.Stream {
		mode = "sse"
	}
	caps := []string{"chat.v1"}
	if hasTools, err := ExtractTools(body); err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid chat body", err)
	} else if hasTools {
		caps = append(caps, "tools", "tool_stream")
	}
	return meta.RequestMeta{
		OperationID:  "openai.chat",
		RouteKey:     req.Model,
		ResponseMode: mode,
		RequiredCaps: caps,
		Extensions: map[string]any{
			"protocol":   "openai-chat",
			"wireFormat": mode,
		},
	}, nil
}

// EncodeModelsList encodes authorized model visibility without upstream fetch.
func (*instance) EncodeModelsList(req protocol.ModelsListRequest) (body []byte, ok bool, err error) {
	return protocol.EncodeModelsList(req)
}

// Encode restores the external model alias in JSON or same-protocol SSE.
func (i *instance) Encode(_ context.Context, _ int, body []byte) ([]byte, error) {
	if looksLikeSSE(body) {
		return i.rewriteSSEModels(body, i.externalModel)
	}
	if err := i.checkJSONSize(body); err != nil {
		return nil, err
	}
	return i.rewriteJSONModel(body, i.externalModel)
}

// EncodeUpstream applies the pool's model alias and optional, explicitly
// enabled OpenAI stream usage request.
func (i *instance) EncodeUpstream(_ context.Context, in plugin.ExecuteInput) (body []byte, headers map[string]string, err error) {
	if err := i.checkJSONSize(in.Body); err != nil {
		return nil, nil, err
	}
	if err := i.ValidateBeforeSend(in.Body); err != nil {
		return nil, nil, err
	}
	req, err := ParseRequest(in.Body)
	if err != nil {
		return nil, nil, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid chat body", err)
	}
	body, err = req.UpstreamBody("", i.cfg.RequestOptions)
	if err != nil {
		return nil, nil, plugin.WrapError(plugin.KindBusinessReject, "bad_json", "invalid chat options", err)
	}
	headers = cloneStrings(in.Headers)
	if headers == nil {
		headers = make(map[string]string)
	}
	if !hasHeader(headers, "Content-Type") {
		headers["Content-Type"] = "application/json"
	}
	return body, headers, nil
}

// DecodeUpstream extracts only upstream-reported usage. Estimated or simulated
// token fields are deliberately ignored.
func (i *instance) DecodeUpstream(
	_ context.Context,
	_ int,
	headers map[string]string,
	body []byte,
) (meta.RequestMeta, error) {
	if i.cfg.UsageAvailability == "not_applicable" {
		return meta.RequestMeta{Extensions: map[string]any{
			"protocol":    "openai-chat",
			"usageSource": "upstream",
			"usage": meta.Usage{
				Availability: meta.UsageNotApplicable,
				Semantics:    i.cfg.UsageSemantics,
			},
		}}, nil
	}
	if strings.Contains(strings.ToLower(headerValue(headers, "Content-Type")), "text/event-stream") || looksLikeSSE(body) {
		return i.decodeSSE(body)
	}
	if err := i.checkJSONSize(body); err != nil {
		return meta.RequestMeta{}, err
	}
	var response wireResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return meta.RequestMeta{}, plugin.WrapError(plugin.KindInvalidOutput, "bad_upstream_json", "invalid upstream chat response", err)
	}
	usage := i.makeUsage(response.Usage, true)
	return i.responseMeta(response.Model, "json", usage), nil
}

type wireResponse struct {
	Model string     `json:"model"`
	Usage *wireUsage `json:"usage"`
}

type wireUsage struct {
	Input  *int64 `json:"prompt_tokens"`
	Output *int64 `json:"completion_tokens"`
	Total  *int64 `json:"total_tokens"`
}

func (i *instance) decodeSSE(body []byte) (meta.RequestMeta, error) {
	var aggregate wireUsage
	var model string
	sawUsage := false
	done := false
	for line := range bytes.SplitSeq(body, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || !bytes.HasPrefix(trimmed, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
		if len(payload) > i.cfg.MaxSSEEventBytes {
			return meta.RequestMeta{}, plugin.NewError(plugin.KindInvalidOutput, "sse_event_too_large", "upstream SSE event exceeds configured limit")
		}
		if bytes.Equal(payload, []byte("[DONE]")) {
			done = true
			continue
		}
		var event wireResponse
		if err := json.Unmarshal(payload, &event); err != nil {
			return meta.RequestMeta{}, plugin.WrapError(plugin.KindInvalidOutput, "bad_sse_json", "invalid upstream SSE data", err)
		}
		if event.Model != "" {
			model = event.Model
		}
		if event.Usage != nil {
			sawUsage = true
			mergeWireUsage(&aggregate, event.Usage, i.cfg.UsageSemantics)
		}
	}
	var usage *wireUsage
	if sawUsage {
		usage = &aggregate
	}
	return i.responseMeta(model, "sse", i.makeUsage(usage, done)), nil
}

func (i *instance) responseMeta(upstreamModel, wireFormat string, usage meta.Usage) meta.RequestMeta {
	external := i.externalModel(upstreamModel)
	return meta.RequestMeta{
		RouteKey: external,
		Extensions: map[string]any{
			"protocol":      "openai-chat",
			"wireFormat":    wireFormat,
			"upstreamModel": upstreamModel,
			"externalModel": external,
			"usageSource":   "upstream",
			"usage":         usage,
		},
	}
}

func (i *instance) makeUsage(value *wireUsage, final bool) meta.Usage {
	usage := meta.Usage{Availability: meta.UsageMissing, Semantics: i.cfg.UsageSemantics}
	if value == nil {
		return usage
	}
	usage.InputTokens = cloneInt64(value.Input)
	usage.OutputTokens = cloneInt64(value.Output)
	usage.TotalTokens = cloneInt64(value.Total)
	reported := 0
	for _, field := range []*int64{usage.InputTokens, usage.OutputTokens, usage.TotalTokens} {
		if field != nil {
			reported++
		}
	}
	if final && reported == 3 {
		usage.Availability = meta.UsageReported
	} else if reported > 0 {
		usage.Availability = meta.UsagePartial
	}
	return usage
}

func (i *instance) rewriteJSONModel(body []byte, mapper func(string) string) ([]byte, error) {
	var object map[string]any
	if err := json.Unmarshal(body, &object); err != nil {
		return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_response_json", "invalid chat response", err)
	}
	if model, ok := object["model"].(string); ok {
		object["model"] = mapper(model)
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return nil, plugin.WrapError(plugin.KindInternal, "encode_json", "encode chat response", err)
	}
	return encoded, nil
}

func (i *instance) rewriteSSEModels(body []byte, mapper func(string) string) ([]byte, error) {
	lines := bytes.Split(body, []byte{'\n'})
	for index, line := range lines {
		trimmed := bytes.TrimSpace(line)
		if !bytes.HasPrefix(trimmed, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(bytes.TrimPrefix(trimmed, []byte("data:")))
		if len(payload) > i.cfg.MaxSSEEventBytes {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "sse_event_too_large", "SSE event exceeds configured limit")
		}
		if bytes.Equal(payload, []byte("[DONE]")) {
			continue
		}
		rewritten, err := i.rewriteJSONModel(payload, mapper)
		if err != nil {
			return nil, err
		}
		lines[index] = append([]byte("data: "), rewritten...)
	}
	return bytes.Join(lines, []byte{'\n'}), nil
}

func (i *instance) checkJSONSize(body []byte) error {
	if len(body) > i.cfg.MaxJSONBytes {
		return plugin.NewError(plugin.KindBusinessReject, "json_too_large", "chat JSON exceeds configured limit")
	}
	return nil
}

func (i *instance) externalModel(upstream string) string {
	if external := i.reverseAliases[upstream]; external != "" {
		return external
	}
	return upstream
}

func mergeWireUsage(dst, src *wireUsage, semantics string) {
	if semantics == "incremental" {
		dst.Input = addInt64(dst.Input, src.Input)
		dst.Output = addInt64(dst.Output, src.Output)
		dst.Total = addInt64(dst.Total, src.Total)
		return
	}
	if src.Input != nil {
		dst.Input = cloneInt64(src.Input)
	}
	if src.Output != nil {
		dst.Output = cloneInt64(src.Output)
	}
	if src.Total != nil {
		dst.Total = cloneInt64(src.Total)
	}
}

func addInt64(current, delta *int64) *int64 {
	if delta == nil {
		return current
	}
	value := *delta
	if current != nil {
		value += *current
	}
	return &value
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneStrings(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	cloned := make(map[string]string, len(values))
	maps.Copy(cloned, values)
	return cloned
}

func looksLikeSSE(body []byte) bool {
	return bytes.HasPrefix(bytes.TrimSpace(body), []byte("data:"))
}

func hasHeader(headers map[string]string, want string) bool {
	return headerValue(headers, want) != ""
}

func headerValue(headers map[string]string, want string) string {
	for key, value := range headers {
		if strings.EqualFold(key, want) {
			return value
		}
	}
	return ""
}

var _ plugin.Factory = Factory{}
var _ plugin.Identifier = (*instance)(nil)
var _ plugin.Decoder = (*instance)(nil)
var _ plugin.Encoder = (*instance)(nil)
var _ plugin.UpstreamEncoder = (*instance)(nil)
var _ plugin.UpstreamDecoder = (*instance)(nil)
