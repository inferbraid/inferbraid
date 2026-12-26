// Package apikey implements the builtin API-key Auth plugin.
package apikey

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// KeyStore resolves namespace-scoped caller API keys from a hot-synced local
// data-plane view without touching the control-plane Store.
type KeyStore interface {
	Lookup(namespace, entryID, token string) (plugin.AuthResult, bool)
}

type entryScopeKey struct{}

type entryScope struct {
	namespace string
	entryID   string
}

// WithEntryScope attaches the matched Entry namespace and ID to ctx so
// api-key@builtin can evaluate namespace-scoped caller keys.
func WithEntryScope(ctx context.Context, namespace, entryID string) context.Context {
	return context.WithValue(ctx, entryScopeKey{}, entryScope{
		namespace: namespace,
		entryID:   entryID,
	})
}

func entryScopeFrom(ctx context.Context) entryScope {
	scope, _ := ctx.Value(entryScopeKey{}).(entryScope)
	return scope
}

// Factory registers api-key@builtin.
type Factory struct {
	Store KeyStore
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "api-key",
		Version:  "builtin",
		Category: plugin.CategoryAuth,
		Runtime:  plugin.RuntimeBuiltin,
		// Verify/Enrich carriers are intentionally closed until their request
		// path is wired; api-key is a primary Authenticate plugin only.
		Stages: []string{plugin.StageAuthenticate},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"header":{"type":"string","minLength":1},
				"keys":{"type":"object"},
				"keyHashes":{"type":"object"},
				"useGlobalKeys":{"type":"boolean"},
				"authDomain":{"type":"string","minLength":1},
				"mode":{"type":"string","enum":["authenticate","verify","enrich"]},
				"allowedAttrKeys":{"type":"array","items":{"type":"string"}},
				"allowedModels":{"type":"array","items":{"type":"string"}}
			},
			"additionalProperties":false
		}`,
	}
}

type keyBinding struct {
	Subject       string            `json:"subject"`
	Attrs         map[string]string `json:"attrs,omitempty"`
	AllowedModels *[]string         `json:"allowedModels,omitempty"`
}

// hashedKeyBinding holds irreversible verification material. Salt and Hash are
// hex encoded; the digest is SHA-256(salt || callerKey). The salt is not secret
// and may be published as metadata, but the digest cannot reveal the caller key.
type hashedKeyBinding struct {
	Algorithm     string            `json:"algorithm,omitempty"`
	Salt          string            `json:"salt"`
	Hash          string            `json:"hash"`
	Subject       string            `json:"subject"`
	Attrs         map[string]string `json:"attrs,omitempty"`
	AllowedModels *[]string         `json:"allowedModels,omitempty"`
}

type verifiedKey struct {
	id      string
	salt    []byte
	hash    []byte
	binding keyBinding
}

type config struct {
	Header          string                      `json:"header"`
	Keys            map[string]keyBinding       `json:"keys"`
	KeyHashes       map[string]hashedKeyBinding `json:"keyHashes"`
	UseGlobalKeys   bool                        `json:"useGlobalKeys"`
	Domain          string                      `json:"authDomain"`
	Mode            string                      `json:"mode"`
	AllowedAttrKeys []string                    `json:"allowedAttrKeys"`
	AllowedModels   *[]string                   `json:"allowedModels"`
}

type instance struct {
	cfg    config
	hashed []verifiedKey
	store  KeyStore
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{Header: "Authorization", Domain: "api-key", Mode: "authenticate"}
	if len(bytes.TrimSpace(raw)) > 0 {
		var envelope struct {
			Header          string                      `json:"header"`
			Keys            map[string]json.RawMessage  `json:"keys"`
			KeyHashes       map[string]hashedKeyBinding `json:"keyHashes"`
			UseGlobalKeys   bool                        `json:"useGlobalKeys"`
			Domain          string                      `json:"authDomain"`
			Mode            string                      `json:"mode"`
			AllowedAttrKeys []string                    `json:"allowedAttrKeys"`
			AllowedModels   *[]string                   `json:"allowedModels"`
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&envelope); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid api-key config", err)
		}
		cfg.Header = envelope.Header
		cfg.UseGlobalKeys = envelope.UseGlobalKeys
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
		cfg.KeyHashes = envelope.KeyHashes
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
	if len(cfg.Keys) == 0 && len(cfg.KeyHashes) == 0 && !cfg.UseGlobalKeys {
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
	inst := &instance{cfg: cfg, hashed: make([]verifiedKey, 0, len(cfg.KeyHashes)), store: f.Store}
	for id, hashed := range cfg.KeyHashes {
		if strings.TrimSpace(id) == "" || strings.TrimSpace(hashed.Subject) == "" {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "api-key hash id and subject must not be empty")
		}
		if hashed.Algorithm != "" && hashed.Algorithm != "sha256" {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "api-key hash algorithm must be sha256")
		}
		salt, err := hex.DecodeString(hashed.Salt)
		if err != nil || len(salt) == 0 {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "api-key hash salt must be non-empty hex")
		}
		digest, err := hex.DecodeString(hashed.Hash)
		if err != nil || len(digest) != sha256.Size {
			return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "api-key hash must be a SHA-256 digest in hex")
		}
		inst.hashed = append(inst.hashed, verifiedKey{
			id:   id,
			salt: salt,
			hash: digest,
			binding: keyBinding{
				Subject:       hashed.Subject,
				Attrs:         hashed.Attrs,
				AllowedModels: hashed.AllowedModels,
			},
		})
	}
	slices.SortFunc(inst.hashed, func(a, b verifiedKey) int { return strings.Compare(a.id, b.id) })
	return inst, nil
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
func (i *instance) Authenticate(ctx context.Context, in plugin.AuthInput) (plugin.AuthResult, error) {
	token := extractBearer(headerValue(in.Headers, i.cfg.Header))
	if token == "" {
		return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: "missing api key"}, nil
	}
	if binding, ok := i.cfg.Keys[token]; ok {
		return i.resultFor(binding), nil
	}
	for _, candidate := range i.hashed {
		sum := sha256.New()
		_, _ = sum.Write(candidate.salt)
		_, _ = sum.Write([]byte(token))
		if subtle.ConstantTimeCompare(sum.Sum(nil), candidate.hash) == 1 {
			return i.resultFor(candidate.binding), nil
		}
	}
	if i.store != nil {
		scope := entryScopeFrom(ctx)
		lookup := i.store.Lookup
		if tracked, ok := i.store.(interface {
			LookupContext(context.Context, string, string, string) (plugin.AuthResult, bool)
		}); ok {
			lookup = func(namespace, entryID, token string) (plugin.AuthResult, bool) {
				return tracked.LookupContext(ctx, namespace, entryID, token)
			}
		}
		if res, ok := lookup(scope.namespace, scope.entryID, token); ok {
			return i.resultFor(keyBinding{
				Subject:       res.Subject.ID,
				Attrs:         res.Attrs,
				AllowedModels: res.AllowedModels,
			}), nil
		}
	}
	return plugin.AuthResult{Rejected: true, RejectCode: "unauthorized", RejectMessage: "invalid api key"}, nil
}

func (i *instance) resultFor(binding keyBinding) plugin.AuthResult {
	subject := meta.Subject{ID: binding.Subject, AuthDomain: i.cfg.Domain}
	attrs := filterAttrs(binding.Attrs, i.cfg.AllowedAttrKeys)
	models := mergeModels(binding.AllowedModels, i.cfg.AllowedModels)
	// Verify and Enrich re-assert the same primary identity; they never widen
	// attrs or models. The mode does not change how the caller key is verified.
	return plugin.AuthResult{
		Subject: subject, Attrs: attrs, AllowedModels: models,
		CredentialHeaders: credentialHeaders(i.cfg.Header),
	}
}

// AuthHeader returns the request header configured to carry the caller key.
// An empty or invalid configuration falls back to Authorization, the same
// default used by the plugin instance.
func AuthHeader(raw []byte) string {
	var cfg struct {
		Header string `json:"header"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		_ = json.Unmarshal(raw, &cfg)
	}
	if cfg.Header == "" {
		return "Authorization"
	}
	return cfg.Header
}

// CallerAuthFields lists inbound headers that carry caller credentials for
// this configuration. Hosts constructing outbound requests must strip every
// returned field (plus standard authentication headers) before applying any
// ordinary forwarding rules, then inject only the managed upstream credential.
func CallerAuthFields(raw []byte) []string {
	return credentialHeaders(AuthHeader(raw))
}

func credentialHeaders(header string) []string {
	fields := []string{header, "Cookie"}
	seen := make(map[string]struct{}, len(fields))
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		key := strings.ToLower(strings.TrimSpace(field))
		if key == "" {
			continue
		}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, strings.TrimSpace(field))
	}
	return out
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
