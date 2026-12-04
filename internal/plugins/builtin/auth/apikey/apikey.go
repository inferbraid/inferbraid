// Package apikey implements the builtin API-key Auth plugin.
package apikey

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers api-key@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "api-key",
		Version:  "builtin",
		Category: plugin.CategoryAuth,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageAuthenticate, plugin.StageVerify, plugin.StageEnrich},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"header":{"type":"string","minLength":1},
				"keys":{"type":"object"},
				"authDomain":{"type":"string","minLength":1},
				"mode":{"type":"string","enum":["authenticate","verify","enrich"]},
				"allowedAttrKeys":{"type":"array","items":{"type":"string"}},
				"allowedModels":{"type":"array","items":{"type":"string"}}
			},
			"required":["keys"],
			"additionalProperties":false
		}`,
	}
}

type keyBinding struct {
	Subject       string            `json:"subject"`
	Attrs         map[string]string `json:"attrs,omitempty"`
	AllowedModels *[]string         `json:"allowedModels,omitempty"`
}

type config struct {
	Header          string                `json:"header"`
	Keys            map[string]keyBinding `json:"keys"`
	Domain          string                `json:"authDomain"`
	Mode            string                `json:"mode"`
	AllowedAttrKeys []string              `json:"allowedAttrKeys"`
	AllowedModels   *[]string             `json:"allowedModels"`
}

type instance struct {
	cfg config
}

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{Header: "Authorization", Domain: "api-key", Mode: "authenticate"}
	if len(bytes.TrimSpace(raw)) > 0 {
		var envelope struct {
			Header          string                     `json:"header"`
			Keys            map[string]json.RawMessage `json:"keys"`
			Domain          string                     `json:"authDomain"`
			Mode            string                     `json:"mode"`
			AllowedAttrKeys []string                   `json:"allowedAttrKeys"`
			AllowedModels   *[]string                  `json:"allowedModels"`
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&envelope); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid api-key config", err)
		}
		cfg.Header = envelope.Header
		cfg.Domain = envelope.Domain
		cfg.Mode = envelope.Mode
		cfg.AllowedAttrKeys = envelope.AllowedAttrKeys
		cfg.AllowedModels = envelope.AllowedModels
		cfg.Keys = make(map[string]keyBinding, len(envelope.Keys))
		for key, rawBinding := range envelope.Keys {
			binding, err := decodeKeyBinding(rawBinding)
			if err != nil {
				return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid api-key binding", err)
			}
			cfg.Keys[key] = binding
		}
	}
	if cfg.Header == "" {
		cfg.Header = "Authorization"
	}
	if cfg.Domain == "" {
		cfg.Domain = "api-key"
	}
	if cfg.Mode == "" {
		cfg.Mode = "authenticate"
	}
	switch cfg.Mode {
	case "authenticate", "verify", "enrich":
	default:
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "api-key mode must be authenticate, verify, or enrich")
	}
	if len(cfg.Keys) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "api-key keys must not be empty")
	}
	for key, binding := range cfg.Keys {
		if strings.TrimSpace(key) == "" || strings.TrimSpace(binding.Subject) == "" {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "api-key keys and subjects must not be empty")
		}
		if binding.AllowedModels != nil && len(*binding.AllowedModels) == 0 {
			// Empty grant is legal config; runtime rejects all models.
			continue
		}
	}
	return &instance{cfg: cfg}, nil
}

func decodeKeyBinding(raw json.RawMessage) (keyBinding, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return keyBinding{}, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "empty key binding")
	}
	if raw[0] == '"' {
		var subject string
		if err := json.Unmarshal(raw, &subject); err != nil {
			return keyBinding{}, err
		}
		return keyBinding{Subject: subject}, nil
	}
	var binding keyBinding
	if err := json.Unmarshal(raw, &binding); err != nil {
		return keyBinding{}, err
	}
	return binding, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Authenticate implements plugin.Authenticator for Authenticate/Verify/Enrich mounts.
func (i *instance) Authenticate(_ context.Context, in plugin.AuthInput) (plugin.AuthResult, error) {
	token := extractBearer(headerValue(in.Headers, i.cfg.Header))
	if token == "" {
		return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: "missing api key"}, nil
	}
	binding, ok := i.cfg.Keys[token]
	if !ok {
		return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: "invalid api key"}, nil
	}

	subject := meta.Subject{ID: binding.Subject, AuthDomain: i.cfg.Domain}
	attrs := filterAttrs(binding.Attrs, i.cfg.AllowedAttrKeys)
	models := mergeModels(binding.AllowedModels, i.cfg.AllowedModels)

	switch i.cfg.Mode {
	case "verify":
		// Verify re-asserts the same primary identity; attrs/models may only shrink.
		return plugin.AuthResult{Subject: subject, Attrs: attrs, AllowedModels: models}, nil
	case "enrich":
		// Enrich must not replace identity; only allowed attrs / narrower models.
		return plugin.AuthResult{Subject: subject, Attrs: attrs, AllowedModels: models}, nil
	default:
		return plugin.AuthResult{Subject: subject, Attrs: attrs, AllowedModels: models}, nil
	}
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

func extractBearer(raw string) string {
	token := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(token), "bearer ") {
		token = strings.TrimSpace(token[7:])
	}
	return token
}

func filterAttrs(in map[string]string, allowed []string) meta.Attrs {
	if len(in) == 0 {
		return meta.Attrs{}
	}
	if len(allowed) == 0 {
		// No allow-list: still return configured attrs for primary auth.
		out := meta.Attrs{}
		maps.Copy(out, in)
		return out
	}
	permit := make(map[string]struct{}, len(allowed))
	for _, k := range allowed {
		permit[k] = struct{}{}
	}
	out := meta.Attrs{}
	for k, v := range in {
		if _, ok := permit[k]; ok {
			out[k] = v
		}
	}
	return out
}

func mergeModels(perKey, global *[]string) *[]string {
	if perKey != nil {
		cp := append([]string(nil), (*perKey)...)
		return &cp
	}
	if global != nil {
		cp := append([]string(nil), (*global)...)
		return &cp
	}
	return nil
}

var _ plugin.Factory = Factory{}
var _ plugin.Authenticator = (*instance)(nil)
