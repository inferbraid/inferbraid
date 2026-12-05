// Package forwardauth implements the builtin forward-auth Auth plugin.
// External responses are mapped through an explicit trusted field map; arbitrary
// response headers never become trusted attrs.
package forwardauth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// HTTPDoer is the host-injected HTTP capability. Plugins never dial on their own.
type HTTPDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// Factory registers forward-auth@builtin.
type Factory struct {
	HTTP HTTPDoer
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "forward-auth",
		Version:  "builtin",
		Category: plugin.CategoryAuth,
		Runtime:  plugin.RuntimeBuiltin,
		// Auth Verify/Enrich carriers are closed by the stage contract.
		Stages: []string{plugin.StageAuthenticate},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"url":{"type":"string","minLength":1},
				"method":{"type":"string"},
				"forwardHeaders":{"type":"array","items":{"type":"string"}},
				"timeoutMs":{"type":"integer","minimum":1},
				"authDomain":{"type":"string"},
				"mode":{"type":"string","enum":["authenticate","verify","enrich"]},
				"mapping":{
					"type":"object",
					"properties":{
						"subjectHeader":{"type":"string","minLength":1},
						"attrHeaders":{"type":"object"},
						"allowedModelsHeader":{"type":"string"},
						"rejectStatusCodes":{"type":"array","items":{"type":"integer"}}
					},
					"required":["subjectHeader"],
					"additionalProperties":false
				}
			},
			"required":["url","mapping"],
			"additionalProperties":false
		}`,
	}
}

type mapping struct {
	SubjectHeader       string            `json:"subjectHeader"`
	AttrHeaders         map[string]string `json:"attrHeaders"`
	AllowedModelsHeader string            `json:"allowedModelsHeader"`
	RejectStatusCodes   []int             `json:"rejectStatusCodes"`
}

type config struct {
	URL            string   `json:"url"`
	Method         string   `json:"method"`
	ForwardHeaders []string `json:"forwardHeaders"`
	TimeoutMs      int      `json:"timeoutMs"`
	Domain         string   `json:"authDomain"`
	Mode           string   `json:"mode"`
	Mapping        mapping  `json:"mapping"`
}

type instance struct {
	cfg  config
	http HTTPDoer
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	if f.HTTP == nil {
		return nil, plugin.NewError(plugin.KindUnavailable, "missing_host_http", "forward-auth requires a host HTTP client")
	}
	cfg := config{
		Method:    http.MethodGet,
		TimeoutMs: 1000,
		Domain:    "forward-auth",
		Mode:      "authenticate",
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid forward-auth config", err)
		}
	}
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "forward-auth url is required")
	}
	if strings.TrimSpace(cfg.Mapping.SubjectHeader) == "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "forward-auth mapping.subjectHeader is required")
	}
	if cfg.Method == "" {
		cfg.Method = http.MethodGet
	}
	if cfg.TimeoutMs <= 0 {
		cfg.TimeoutMs = 1000
	}
	if cfg.Domain == "" {
		cfg.Domain = "forward-auth"
	}
	if cfg.Mode == "" {
		cfg.Mode = "authenticate"
	}
	if len(cfg.Mapping.RejectStatusCodes) == 0 {
		cfg.Mapping.RejectStatusCodes = []int{http.StatusUnauthorized, http.StatusForbidden}
	}
	return &instance{cfg: cfg, http: f.HTTP}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// CallerAuthFields lists inbound fields forwarded to the authentication
// service. They are treated as caller credential carriers on model egress.
func CallerAuthFields(raw []byte) []string {
	var cfg struct {
		ForwardHeaders []string `json:"forwardHeaders"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &cfg)
	}
	return credentialHeaders(cfg.ForwardHeaders)
}

func credentialHeaders(forwarded []string) []string {
	seen := make(map[string]struct{}, len(forwarded)+1)
	fields := make([]string, 0, len(forwarded)+1)
	for _, field := range append(slices.Clone(forwarded), "Cookie") {
		field = strings.TrimSpace(field)
		key := strings.ToLower(field)
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		fields = append(fields, field)
	}
	return fields
}

// Authenticate calls the external auth service and applies the trusted mapping only.
func (i *instance) Authenticate(ctx context.Context, in plugin.AuthInput) (plugin.AuthResult, error) {
	reqCtx, cancel := context.WithTimeout(ctx, time.Duration(i.cfg.TimeoutMs)*time.Millisecond)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, i.cfg.Method, i.cfg.URL, nil)
	if err != nil {
		return plugin.AuthResult{}, plugin.WrapError(plugin.KindInternal, "forward_auth_request", "failed to build forward-auth request", err)
	}
	for _, name := range i.cfg.ForwardHeaders {
		if v := headerValue(in.Headers, name); v != "" {
			req.Header.Set(name, v)
		}
	}
	// Never invent trusted identity from unmapped headers.
	resp, err := i.http.Do(req)
	if err != nil {
		return plugin.AuthResult{}, plugin.WrapError(plugin.KindUnavailable, "forward_auth_transport", "forward-auth upstream failed", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))

	if slices.Contains(i.cfg.Mapping.RejectStatusCodes, resp.StatusCode) {
		return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: "forward-auth rejected"}, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: "forward-auth unexpected status"}, nil
	}

	subjectID := strings.TrimSpace(resp.Header.Get(i.cfg.Mapping.SubjectHeader))
	if subjectID == "" {
		return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: "forward-auth missing mapped subject"}, nil
	}

	attrs := meta.Attrs{}
	for headerName, attrKey := range i.cfg.Mapping.AttrHeaders {
		if attrKey == "" {
			continue
		}
		if v := strings.TrimSpace(resp.Header.Get(headerName)); v != "" {
			attrs[attrKey] = v
		}
	}

	var models *[]string
	if i.cfg.Mapping.AllowedModelsHeader != "" {
		raw := strings.TrimSpace(resp.Header.Get(i.cfg.Mapping.AllowedModelsHeader))
		// Explicit empty header means grant none.
		if raw == "" && headerPresent(resp.Header, i.cfg.Mapping.AllowedModelsHeader) {
			empty := []string{}
			models = &empty
		} else if raw != "" {
			parts := strings.Split(raw, ",")
			list := make([]string, 0, len(parts))
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p != "" {
					list = append(list, p)
				}
			}
			models = &list
		}
	}

	return plugin.AuthResult{
		Subject:           meta.Subject{ID: subjectID, AuthDomain: i.cfg.Domain},
		Attrs:             attrs,
		AllowedModels:     models,
		CredentialHeaders: credentialHeaders(i.cfg.ForwardHeaders),
	}, nil
}

func headerValue(headers map[string]string, name string) string {
	if headers == nil {
		return ""
	}
	if raw := headers[name]; raw != "" {
		return raw
	}
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return v
		}
	}
	return ""
}

func headerPresent(h http.Header, name string) bool {
	_, ok := h[http.CanonicalHeaderKey(name)]
	return ok
}

var _ plugin.Factory = Factory{}
var _ plugin.Authenticator = (*instance)(nil)
