package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/api/configjson"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
	"github.com/inferbraid/inferbraid/internal/control/discovery"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

var errPreconditionMismatch = errors.New("admin: precondition mismatch")

// declarationSource derives provenance from the authenticated grant and
// dedicated sync headers. JSON bodies cannot set provenance.
func declarationSource(r *http.Request, grant TokenGrant) (adminv1.Source, *adminv1.APIError) {
	kinds := r.Header.Values(adminv1.HeaderSourceKind)
	ids := r.Header.Values(adminv1.HeaderSourceExternalID)
	generations := r.Header.Values(adminv1.HeaderSourceGeneration)
	if !grant.AllowCRDSource {
		if len(kinds)+len(ids)+len(generations) != 0 {
			return adminv1.Source{}, &adminv1.APIError{
				Code: adminv1.ErrorForbidden, Status: http.StatusForbidden,
				Message: "CRD source headers require an authorized Operator credential",
			}
		}
		return adminv1.Source{Kind: adminv1.SourceKindAdmin, ExternalID: grant.Subject}, nil
	}
	if len(kinds) != 1 || strings.TrimSpace(kinds[0]) != adminv1.SourceKindCRD ||
		len(ids) != 1 || strings.TrimSpace(ids[0]) == "" || len(generations) != 1 || strings.TrimSpace(generations[0]) == "" {
		return adminv1.Source{}, invalidArgumentError("CRD source requires one X-InferBraid-Source-Kind=crd and one X-InferBraid-Source-External-Id")
	}
	return adminv1.Source{
		Kind:       adminv1.SourceKindCRD,
		ExternalID: strings.TrimSpace(ids[0]),
		Generation: strings.TrimSpace(r.Header.Get(adminv1.HeaderSourceGeneration)),
	}, nil
}

func (s *Server) beginWrite(w http.ResponseWriter, r *http.Request, grant TokenGrant) (adminv1.Source, bool) {
	source, err := declarationSource(r, grant)
	if err != nil {
		writeAPIError(w, err)
		return adminv1.Source{}, false
	}
	return source, true
}

// entryInput is the PUT body: EntrySpec fields at the top level (the existing
// Admin contract) plus the declaration-level auth mode.
type entryInput struct {
	adminv1.EntrySpec
	AuthMode string `json:"authMode,omitempty"`
}

// entryWithAuthMode keeps Admin-only caller metadata outside the public Entry
// declaration. Older declarations without Entry.AuthMode stay readable.
type entryWithAuthMode struct {
	adminv1.Entry
	// CallerKeys is Admin-only metadata. It is deliberately outside spec so
	// declaration compilation never sees it as plugin configuration.
	CallerKeys []callerKeyMetadata `json:"callerKeys,omitempty"`
}

type callerKeyMetadata struct {
	ID            string            `json:"id"`
	Subject       string            `json:"subject"`
	Attrs         map[string]string `json:"attrs,omitempty"`
	AllowedModels *[]string         `json:"allowedModels,omitempty"`
}

type callerKeyInput struct {
	ID            string            `json:"id,omitempty"`
	Secret        string            `json:"secret,omitempty"`
	Subject       string            `json:"subject"`
	Attrs         map[string]string `json:"attrs,omitempty"`
	AllowedModels *[]string         `json:"allowedModels,omitempty"`
}

type hashedCallerKey struct {
	Algorithm     string            `json:"algorithm,omitempty"`
	Salt          string            `json:"salt"`
	Hash          string            `json:"hash"`
	Subject       string            `json:"subject"`
	Attrs         map[string]string `json:"attrs,omitempty"`
	AllowedModels *[]string         `json:"allowedModels,omitempty"`
}

type legacyKeyBinding struct {
	Subject       string            `json:"subject"`
	Attrs         map[string]string `json:"attrs,omitempty"`
	AllowedModels *[]string         `json:"allowedModels,omitempty"`
	Secret        string            `json:"secret,omitempty"`
}

type entryAuthConfig struct {
	keys          map[string]json.RawMessage
	keyHashes     map[string]json.RawMessage
	callerKeys    []callerKeyInput
	useGlobalKeys bool
	hasGlobalFlag bool
	hmac          json.RawMessage
	raw           map[string]json.RawMessage
}

func (s *Server) handlePutEntry(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "id")
	grant, ok := s.authorize(w, r, adminv1.PermissionEntryWrite, namespace, "")
	if !ok {
		return
	}
	source, ok := s.beginWrite(w, r, grant)
	if !ok {
		return
	}
	var input entryInput
	if !decodeMountDeclaration(w, r, &input) {
		return
	}
	if !grant.allowsEntry(input.ReleaseGroup) {
		denied(w)
		return
	}
	if err := s.validateEntryAuthMode(input.AuthMode, input.EntrySpec); err != nil {
		writeAPIError(w, invalidArgumentError(err.Error()))
		return
	}
	if m := input.PrimaryAuth; m != nil && m.Active == "jwt@builtin" {
		writeAPIError(w, invalidArgumentError(errConfig.Error()))
		return
	}
	current := s.currentEntryAuthConfig(r.Context(), namespace, name)
	spec := input.EntrySpec
	normalized, err := normalizeEntryAuthConfig(spec.PrimaryAuth, current)
	if err != nil {
		writeAPIError(w, invalidArgumentError(err.Error()))
		return
	}
	spec.PrimaryAuth = normalized
	var result entryWithAuthMode
	err = s.saveDeclaration(r.Context(), store.Key{
		Namespace: namespace, Kind: "Entry", Name: name,
	}, r.Header.Get("If-Match"), source, func(meta adminv1.ResourceMeta) ([]byte, error) {
		result = entryWithAuthMode{
			Entry: adminv1.Entry{Meta: meta, Spec: spec, AuthMode: input.AuthMode},
		}
		return json.Marshal(result)
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	// The PUT response is also persisted as an immutable declaration version
	// in merged mode. Keep only compiler-safe plugin config here; caller key
	// metadata stays at the Entry top level.
	writeJSON(w, http.StatusOK, declarationEntry(result))
}

func (s *Server) handleGetEntry(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "id")
	if _, ok := s.authorize(w, r, adminv1.PermissionEntryRead, namespace, ""); !ok {
		return
	}
	var result entryWithAuthMode
	if !s.readDeclaration(w, r, store.Key{Namespace: namespace, Kind: "Entry", Name: name}, &result) {
		return
	}
	writeJSON(w, http.StatusOK, sanitizedEntry(result))
}

// validateEntryAuthMode rejects missing or conflicting entry trust modes.
// Request Host is deliberately never inspected: trust comes from the signed
// declaration and the explicitly selected plugin mount.
func (s *Server) validateEntryAuthMode(mode string, spec adminv1.EntrySpec) error {
	switch mode {
	case "public":
		if spec.PrimaryAuth == nil || strings.TrimSpace(spec.PrimaryAuth.Active) == "" {
			return errors.New("authMode public requires spec.primaryAuth with an active authentication plugin")
		}
	case "trusted":
		if spec.PrimaryAuth == nil && len(spec.AuthPipeline) > 0 {
			return errors.New("authMode trusted with anonymous callers cannot mount spec.authPipeline without spec.primaryAuth")
		}
	case "":
		if s.StrictEntryAuth {
			return errors.New("authMode must be explicitly public or trusted in production")
		}
	default:
		return fmt.Errorf("authMode %q is invalid; use public or trusted", mode)
	}
	return nil
}

func parseEntryAuthConfig(raw json.RawMessage) entryAuthConfig {
	cfg := entryAuthConfig{raw: make(map[string]json.RawMessage)}
	if len(bytes.TrimSpace(raw)) == 0 {
		return cfg
	}
	if err := json.Unmarshal(raw, &cfg.raw); err != nil {
		return entryAuthConfig{raw: make(map[string]json.RawMessage)}
	}
	cfg.keys = decodeRawObject(cfg.raw["keys"])
	cfg.keyHashes = decodeRawObject(cfg.raw["keyHashes"])
	cfg.hmac = cfg.raw["hmacSecret"]
	if rawGlobal, ok := cfg.raw["useGlobalKeys"]; ok {
		cfg.hasGlobalFlag = true
		_ = json.Unmarshal(rawGlobal, &cfg.useGlobalKeys)
	}
	if rawKeys, ok := cfg.raw["callerKeys"]; ok {
		_ = json.Unmarshal(rawKeys, &cfg.callerKeys)
	}
	return cfg
}

func decodeRawObject(raw json.RawMessage) map[string]json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

// authConfigFields mirrors the builtin auth plugin schemas. Declaration
// writes must not carry write-only callerKeys keys or arbitrary fields that
// the plugin registry would reject during warmup.
var authConfigFields = map[string]map[string]bool{
	"api-key@builtin": {
		"header": true, "keyHashes": true, "useGlobalKeys": true, "authDomain": true,
		"mode": true, "allowedAttrKeys": true, "allowedModels": true,
	},
	"jwt@builtin": {
		"header": true, "issuer": true, "audience": true, "audiences": true,
		"algorithm": true, "hmacSecret": true, "rsaPublicKeyPEM": true,
		"subjectClaim": true, "authDomain": true, "attrClaims": true,
		"allowedModelsClaim": true, "allowedAttrKeys": true,
		"mode": true, "clockSkewSeconds": true,
	},
}

// schemaAuthConfig keeps only fields declared by a known auth plugin schema.
// Unknown plugins keep their existing config so this fix stays scoped to the
// builtin credential mounts.
func (c entryAuthConfig) schemaAuthConfig(active string) map[string]json.RawMessage {
	allowed, known := authConfigFields[active]
	if !known {
		return c.withoutSecrets()
	}
	out := make(map[string]json.RawMessage, len(c.raw))
	for key, value := range c.raw {
		if allowed[key] {
			out[key] = value
		}
	}
	return out
}

func (c entryAuthConfig) withoutSecrets() map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(c.raw))
	for key, value := range c.raw {
		switch key {
		case "keys", "keyHashes", "callerKeys", "hmacSecret":
			continue
		}
		out[key] = value
	}
	return out
}

func (s *Server) currentEntryAuthConfig(ctx context.Context, namespace, name string) entryAuthConfig {
	empty := entryAuthConfig{raw: make(map[string]json.RawMessage)}
	if s.Store == nil {
		return empty
	}
	object, err := s.Store.Snapshot(ctx, store.Key{Namespace: namespace, Kind: "Entry", Name: name})
	if err != nil {
		return empty
	}
	var current entryWithAuthMode
	if err := json.Unmarshal(object.Payload, &current); err != nil || current.Spec.PrimaryAuth == nil {
		return empty
	}
	return parseEntryAuthConfig(current.Spec.PrimaryAuth.Config)
}

// normalizeEntryAuthConfig converts write-only caller key material into
// irreversible verification material before it reaches the Store or a plan.
func normalizeEntryAuthConfig(mount *adminv1.PluginMount, current entryAuthConfig) (*adminv1.PluginMount, error) {
	if mount == nil {
		return nil, nil
	}
	// Preserve an absent config on a config-free forward-auth declaration.
	// Preview still rejects this unwired capability.
	if mount.Active == "forward-auth@builtin" && len(mount.Config) == 0 {
		return mount, nil
	}
	incoming := parseEntryAuthConfig(mount.Config)
	out := incoming.schemaAuthConfig(mount.Active)
	switch mount.Active {
	case "api-key@builtin":
		useGlobal := incoming.useGlobalKeys
		if !incoming.hasGlobalFlag && current.useGlobalKeys {
			useGlobal = true
		}
		if useGlobal {
			out["useGlobalKeys"] = json.RawMessage("true")
		}
		hashes, err := mergeCallerKeyHashes(incoming, current, useGlobal)
		if err != nil {
			return nil, err
		}
		if len(hashes) > 0 {
			encoded, err := json.Marshal(hashes)
			if err != nil {
				return nil, fmt.Errorf("encode caller key hashes: %w", err)
			}
			out["keyHashes"] = encoded
		} else {
			delete(out, "keyHashes")
		}
	case "jwt@builtin":
		// HS256 signing keys are write-only as well. An empty field means keep.
		var secret string
		if incoming.hmac != nil {
			_ = json.Unmarshal(incoming.hmac, &secret)
		}
		switch {
		case strings.TrimSpace(secret) != "":
			out["hmacSecret"] = incoming.hmac
		case current.hmac != nil:
			out["hmacSecret"] = current.hmac
		default:
			return nil, errors.New("jwt hmacSecret is required for HS256")
		}
	default:
		if incoming.hmac != nil {
			out["hmacSecret"] = incoming.hmac
		}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encode auth config: %w", err)
	}
	updated := *mount
	updated.Config = encoded
	return &updated, nil
}

func mergeCallerKeyHashes(incoming, current entryAuthConfig, allowEmpty bool) (map[string]hashedCallerKey, error) {
	result := make(map[string]hashedCallerKey)
	for id, raw := range incoming.keyHashes {
		var hashed hashedCallerKey
		if err := json.Unmarshal(raw, &hashed); err != nil || strings.TrimSpace(hashed.Subject) == "" {
			return nil, fmt.Errorf("invalid caller key hash %q", id)
		}
		result[id] = hashed
	}
	for _, input := range incoming.callerKeys {
		if strings.TrimSpace(input.Secret) != "" {
			id, hashed, err := newHashedCallerKey(input.Secret, input.Subject, input.Attrs, input.AllowedModels)
			if err != nil {
				return nil, err
			}
			result[id] = hashed
			continue
		}
		binding, err := existingCallerKeyBinding(current, input.ID)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(input.Subject) != "" {
			binding.Subject = strings.TrimSpace(input.Subject)
		}
		binding.Attrs = input.Attrs
		if input.AllowedModels != nil {
			binding.AllowedModels = input.AllowedModels
		}
		result[input.ID] = binding
	}
	for secret, raw := range incoming.keys {
		binding, err := decodeLegacyKeyBinding(raw)
		if err != nil {
			return nil, err
		}
		id, hashed, err := newHashedCallerKey(secret, binding.Subject, binding.Attrs, binding.AllowedModels)
		if err != nil {
			return nil, err
		}
		result[id] = hashed
	}
	// If callerKeys was explicitly supplied as an empty array alongside
	// useGlobalKeys, allow clearing legacy inline keys instead of copying them.
	explicitEmptyCallerKeys := false
	if rawCK, exists := incoming.raw["callerKeys"]; exists && len(incoming.callerKeys) == 0 {
		trimmed := bytes.TrimSpace(rawCK)
		explicitEmptyCallerKeys = string(trimmed) == "[]"
	}
	if len(result) == 0 && !explicitEmptyCallerKeys {
		// A normal edit that does not touch credentials keeps all stored material.
		for id, raw := range current.keyHashes {
			var hashed hashedCallerKey
			if err := json.Unmarshal(raw, &hashed); err != nil {
				return nil, fmt.Errorf("stored caller key hash %q is invalid", id)
			}
			result[id] = hashed
		}
		for _, secret := range sortedRawKeys(current.keys) {
			binding, err := decodeLegacyKeyBinding(current.keys[secret])
			if err != nil {
				return nil, err
			}
			id, hashed, err := newHashedCallerKey(secret, binding.Subject, binding.Attrs, binding.AllowedModels)
			if err != nil {
				return nil, err
			}
			result[id] = hashed
		}
	}
	if len(result) == 0 && !allowEmpty {
		return nil, errors.New("api-key requires at least one caller key")
	}
	return result, nil
}

func existingCallerKeyBinding(current entryAuthConfig, id string) (hashedCallerKey, error) {
	if raw, ok := current.keyHashes[id]; ok {
		var binding hashedCallerKey
		if err := json.Unmarshal(raw, &binding); err != nil || strings.TrimSpace(binding.Subject) == "" {
			return hashedCallerKey{}, fmt.Errorf("stored caller key %q is invalid", id)
		}
		return binding, nil
	}
	// Legacy declarations are migrated on the next authenticated edit: the
	// opaque id is an index, never the old secret itself.
	if index, err := strconv.Atoi(strings.TrimPrefix(id, "legacy-")); err == nil &&
		strings.HasPrefix(id, "legacy-") && index >= 0 {
		keys := sortedRawKeys(current.keys)
		if index < len(keys) {
			secret := keys[index]
			binding, err := decodeLegacyKeyBinding(current.keys[secret])
			if err != nil {
				return hashedCallerKey{}, err
			}
			_, hashed, err := newHashedCallerKey(secret, binding.Subject, binding.Attrs, binding.AllowedModels)
			if err != nil {
				return hashedCallerKey{}, err
			}
			return hashed, nil
		}
	}
	return hashedCallerKey{}, fmt.Errorf("caller key %q is not stored; provide a new secret", id)
}

func decodeLegacyKeyBinding(raw json.RawMessage) (legacyKeyBinding, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return legacyKeyBinding{}, errors.New("empty caller key binding")
	}
	if trimmed[0] == '"' {
		var subject string
		if err := json.Unmarshal(trimmed, &subject); err != nil {
			return legacyKeyBinding{}, err
		}
		return legacyKeyBinding{Subject: subject}, nil
	}
	var binding legacyKeyBinding
	if err := json.Unmarshal(trimmed, &binding); err != nil {
		return legacyKeyBinding{}, err
	}
	return binding, nil
}

func newHashedCallerKey(secret, subject string, attrs map[string]string, models *[]string) (string, hashedCallerKey, error) {
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return "", hashedCallerKey{}, errors.New("each caller key needs a subject")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", hashedCallerKey{}, fmt.Errorf("generate caller key salt: %w", err)
	}
	sum := sha256.New()
	_, _ = sum.Write(salt)
	_, _ = sum.Write([]byte(secret))
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return "", hashedCallerKey{}, fmt.Errorf("generate caller key id: %w", err)
	}
	return "key-" + hex.EncodeToString(id), hashedCallerKey{
		Algorithm:     "sha256",
		Salt:          hex.EncodeToString(salt),
		Hash:          hex.EncodeToString(sum.Sum(nil)),
		Subject:       subject,
		Attrs:         attrs,
		AllowedModels: models,
	}, nil
}

func sortedRawKeys(values map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// declarationEntry is the compiler-safe PUT response. In merged mode the
// response body is saved as an immutable declaration version, so its plugin
// config must contain only schema fields and no Admin-only callerKeys.
func declarationEntry(entry entryWithAuthMode) entryWithAuthMode {
	result := entry
	result.CallerKeys = callerKeyMetadataFromConfig(parseEntryAuthConfig(primaryAuthConfig(entry.Spec.PrimaryAuth)))
	result.Spec.PrimaryAuth = primaryAuthForDeclaration(entry.Spec.PrimaryAuth)
	return result
}

// sanitizedEntry strips write-only credentials and verification material from
// read responses while keeping non-sensitive caller key metadata at the top
// level for ordinary edits.
func sanitizedEntry(entry entryWithAuthMode) entryWithAuthMode {
	result := entry
	result.CallerKeys = callerKeyMetadataFromConfig(parseEntryAuthConfig(primaryAuthConfig(entry.Spec.PrimaryAuth)))
	result.Spec.PrimaryAuth = sanitizedPrimaryAuth(entry.Spec.PrimaryAuth)
	return result
}

func primaryAuthConfig(mount *adminv1.PluginMount) json.RawMessage {
	if mount == nil {
		return nil
	}
	return mount.Config
}

func primaryAuthForDeclaration(mount *adminv1.PluginMount) *adminv1.PluginMount {
	if mount == nil {
		return nil
	}
	current := parseEntryAuthConfig(mount.Config)
	return mountWithConfig(mount, current.schemaAuthConfig(mount.Active))
}

func sanitizedPrimaryAuth(mount *adminv1.PluginMount) *adminv1.PluginMount {
	if mount == nil {
		return nil
	}
	current := parseEntryAuthConfig(mount.Config)
	out := current.schemaAuthConfig(mount.Active)
	delete(out, "keyHashes")
	delete(out, "hmacSecret")
	return mountWithConfig(mount, out)
}

func mountWithConfig(mount *adminv1.PluginMount, config map[string]json.RawMessage) *adminv1.PluginMount {
	if len(mount.Config) == 0 && len(config) == 0 {
		return mount
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		updated := *mount
		return &updated
	}
	updated := *mount
	updated.Config = encoded
	return &updated
}

func callerKeyMetadataFromConfig(cfg entryAuthConfig) []callerKeyMetadata {
	out := make([]callerKeyMetadata, 0, len(cfg.keyHashes)+len(cfg.keys))
	for id, raw := range cfg.keyHashes {
		var hashed hashedCallerKey
		if err := json.Unmarshal(raw, &hashed); err != nil || strings.TrimSpace(hashed.Subject) == "" {
			continue
		}
		out = append(out, callerKeyMetadata{
			ID: id, Subject: hashed.Subject, Attrs: hashed.Attrs, AllowedModels: hashed.AllowedModels,
		})
	}
	for index, secret := range sortedRawKeys(cfg.keys) {
		binding, err := decodeLegacyKeyBinding(cfg.keys[secret])
		if err != nil || strings.TrimSpace(binding.Secret) != "" {
			continue
		}
		out = append(out, callerKeyMetadata{
			ID: fmt.Sprintf("legacy-%d", index), Subject: binding.Subject,
			Attrs: binding.Attrs, AllowedModels: binding.AllowedModels,
		})
	}
	slices.SortFunc(out, func(a, b callerKeyMetadata) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func sanitizeEntryPayload(payload []byte) json.RawMessage {
	var entry entryWithAuthMode
	if err := json.Unmarshal(payload, &entry); err != nil {
		return json.RawMessage(`{}`)
	}
	encoded, err := json.Marshal(sanitizedEntry(entry))
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return encoded
}

func (s *Server) handleDeleteEntry(w http.ResponseWriter, r *http.Request) {
	s.deleteDeclaration(w, r, adminv1.PermissionEntryDelete, store.Key{
		Namespace: normalizedNamespace(r.PathValue("ns")), Kind: "Entry", Name: r.PathValue("id"),
	})
}

func (s *Server) handlePutRoute(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "key")
	grant, ok := s.authorize(w, r, adminv1.PermissionRouteWrite, namespace, "")
	if !ok {
		return
	}
	source, ok := s.beginWrite(w, r, grant)
	if !ok {
		return
	}
	var spec adminv1.ModelRouteSpec
	if !decodeMountDeclaration(w, r, &spec) {
		return
	}
	var result adminv1.ModelRoute
	err := s.saveDeclaration(r.Context(), store.Key{
		Namespace: namespace, Kind: "ModelRoute", Name: name,
	}, r.Header.Get("If-Match"), source, func(meta adminv1.ResourceMeta) ([]byte, error) {
		result = adminv1.ModelRoute{Meta: meta, EntryID: r.PathValue("id"), Spec: spec}
		return json.Marshal(result)
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetRoute(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "key")
	if _, ok := s.authorize(w, r, adminv1.PermissionRouteRead, namespace, ""); !ok {
		return
	}
	var result adminv1.ModelRoute
	if !s.readDeclaration(w, r, store.Key{Namespace: namespace, Kind: "ModelRoute", Name: name}, &result) {
		return
	}
	if result.EntryID != r.PathValue("id") {
		writeAPIError(w, notFoundError("model route"))
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeleteRoute(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "key")
	if _, ok := s.authorize(w, r, adminv1.PermissionRouteDelete, namespace, ""); !ok {
		return
	}
	var route adminv1.ModelRoute
	key := store.Key{Namespace: namespace, Kind: "ModelRoute", Name: name}
	if !s.readDeclaration(w, r, key, &route) {
		return
	}
	if route.EntryID != r.PathValue("id") {
		writeAPIError(w, notFoundError("model route"))
		return
	}
	s.deleteAuthorizedDeclaration(w, r, key)
}

func (s *Server) handlePutPool(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	grant, ok := s.authorize(w, r, adminv1.PermissionPoolWrite, namespace, "")
	if !ok {
		return
	}
	source, ok := s.beginWrite(w, r, grant)
	if !ok {
		return
	}
	var spec adminv1.BackendPoolSpec
	if !decodeMountDeclaration(w, r, &spec) {
		return
	}
	if issues := compiler.ValidateExternalPoolSpec(namespace, name, spec); len(issues) != 0 {
		err := invalidArgumentError("invalid external pool")
		err.Issues = issues
		writeAPIError(w, err)
		return
	}
	var result adminv1.BackendPool
	err := s.saveDeclaration(r.Context(), store.Key{
		Namespace: namespace, Kind: "BackendPool", Name: name,
	}, r.Header.Get("If-Match"), source, func(meta adminv1.ResourceMeta) ([]byte, error) {
		result = adminv1.BackendPool{Meta: meta, Spec: spec}
		return json.Marshal(result)
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if err := s.ensureDiscoveryBindingForPool(r.Context(), namespace, result); err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) ensureDiscoveryBindingForPool(ctx context.Context, namespace string, pool adminv1.BackendPool) error {
	if s.DiscoveryAuthority == nil || pool.Spec.Discovery == nil || pool.Meta.UID == "" {
		return nil
	}
	bindingID := pool.Spec.Discovery.EffectiveBindingID(pool.Meta.UID)
	source := pool.Spec.Discovery.EffectiveSource()
	if source == "" {
		source = "dynamic"
	}
	return s.DiscoveryAuthority.CreateBinding(ctx, discovery.BindingKey{
		Namespace: namespace,
		PoolUID:   pool.Meta.UID,
		BindingID: bindingID,
	}, discovery.Definition{
		Source:      source,
		AddressMode: pool.Spec.Discovery.EffectiveAddressMode(),
		Selector:    maps.Clone(pool.Spec.Discovery.Selector),
	})
}

func (s *Server) ensurePlanDiscoveryBindings(ctx context.Context, plan planv1.Plan) error {
	if s.DiscoveryAuthority == nil {
		return nil
	}
	for _, pool := range plan.Pools {
		if pool.DiscoveryBindingID == "" || pool.UID == "" {
			continue
		}
		key := discovery.BindingKey{
			Namespace: pool.PoolNamespace(),
			PoolUID:   pool.UID,
			BindingID: pool.DiscoveryBindingID,
		}
		if binding, err := s.DiscoveryAuthority.Snapshot(ctx, key); err != nil {
			return err
		} else if binding.Retired {
			return discovery.ErrRetired
		}
	}
	return nil
}

func (s *Server) handleGetPool(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	if _, ok := s.authorize(w, r, adminv1.PermissionPoolRead, namespace, ""); !ok {
		return
	}
	var result adminv1.BackendPool
	if !s.readDeclaration(w, r, store.Key{Namespace: namespace, Kind: "BackendPool", Name: name}, &result) {
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeletePool(w http.ResponseWriter, r *http.Request) {
	s.deleteDeclaration(w, r, adminv1.PermissionPoolDelete, store.Key{
		Namespace: normalizedNamespace(r.PathValue("ns")), Kind: "BackendPool", Name: r.PathValue("name"),
	})
}

func (s *Server) handlePutPlugin(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	version := r.PathValue("ver")
	grant, ok := s.authorize(w, r, adminv1.PermissionPluginWrite, namespace, "")
	if !ok {
		return
	}
	source, ok := s.beginWrite(w, r, grant)
	if !ok {
		return
	}
	var spec adminv1.PluginVersionSpec
	if !decodeJSON(w, r, &spec) {
		return
	}
	if spec.Version != "" && spec.Version != version {
		writeAPIError(w, invalidArgumentError("body version does not match path version"))
		return
	}
	spec.Version = version
	var result adminv1.PluginVersion
	err := s.saveDeclaration(r.Context(), store.Key{
		Namespace: namespace, Kind: "PluginVersion", Name: name + "@" + version,
	}, r.Header.Get("If-Match"), source, func(meta adminv1.ResourceMeta) ([]byte, error) {
		result = adminv1.PluginVersion{Meta: meta, Spec: spec}
		return json.Marshal(result)
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetPlugin(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	if _, ok := s.authorize(w, r, adminv1.PermissionPluginRead, namespace, ""); !ok {
		return
	}
	var result adminv1.PluginVersion
	if !s.readDeclaration(w, r, store.Key{
		Namespace: namespace, Kind: "PluginVersion", Name: name + "@" + r.PathValue("ver"),
	}, &result) {
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeletePlugin(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	s.deleteDeclaration(w, r, adminv1.PermissionPluginDelete, store.Key{
		Namespace: namespace, Kind: "PluginVersion", Name: name + "@" + r.PathValue("ver"),
	})
}

func (s *Server) handlePutCredential(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	grant, ok := s.authorize(w, r, adminv1.PermissionCredentialWrite, namespace, "")
	if !ok {
		return
	}
	source, ok := s.beginWrite(w, r, grant)
	if !ok {
		return
	}
	if s.Credentials == nil {
		writeAPIError(w, unavailableError("credential service is not configured"))
		return
	}
	var input adminv1.CredentialWrite
	if !decodeJSON(w, r, &input) {
		return
	}
	result, err := s.Credentials.PutCredential(
		contextWithSource(r.Context(), source),
		namespace,
		name,
		r.Header.Get("If-Match"),
		input,
	)
	clear(input.Material)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	result.Meta.Source = source
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleGetCredential(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	if _, ok := s.authorize(w, r, adminv1.PermissionCredentialRead, namespace, ""); !ok {
		return
	}
	if s.Credentials == nil {
		writeAPIError(w, unavailableError("credential service is not configured"))
		return
	}
	result, err := s.Credentials.GetCredential(r.Context(), namespace, name)
	if err != nil {
		s.writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleDeleteCredential(w http.ResponseWriter, r *http.Request) {
	namespace, name := namespaceAndName(r, "name")
	if _, ok := s.authorize(w, r, adminv1.PermissionCredentialDelete, namespace, ""); !ok {
		return
	}
	if s.Credentials == nil {
		writeAPIError(w, unavailableError("credential service is not configured"))
		return
	}
	if r.Header.Get("If-Match") == "" {
		writeAPIError(w, preconditionError("If-Match is required for delete"))
		return
	}
	if err := s.Credentials.DeleteCredential(r.Context(), namespace, name, r.Header.Get("If-Match")); err != nil {
		s.writeServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) saveDeclaration(
	ctx context.Context,
	key store.Key,
	ifMatch string,
	source adminv1.Source,
	payload func(adminv1.ResourceMeta) ([]byte, error),
) error {
	if s.Store == nil {
		return store.ErrNotSupported
	}
	return s.Store.Txn(ctx, func(tx store.Txn) error {
		current, err := DeclarationHead(ctx, tx, key)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if ifMatch != "" {
				return errPreconditionMismatch
			}
		case err != nil:
			return err
		default:
			if ifMatch == "" || ifMatch != current.Revision {
				return errPreconditionMismatch
			}
		}
		if !requestGrant(ctx).visible(key.Kind, current.Payload) {
			return errScope
		}
		revision, err := newRevision()
		if err != nil {
			return err
		}
		meta := adminv1.ResourceMeta{
			Namespace: key.Namespace,
			Name:      declarationName(key),
			Revision:  revision,
			Source:    source,
		}
		if source.Kind == adminv1.SourceKindCRD && source.ExternalID != "" {
			meta.UID = source.ExternalID
		} else if key.Kind == "BackendPool" || key.Kind == "Entry" || key.Kind == "ModelRoute" {
			meta.UID = key.Kind + "/" + key.Namespace + "/" + declarationName(key)
		}
		data, err := payload(meta)
		if err != nil {
			return err
		}
		if s.safeDeclaration(key, s.localGroup(), data) != nil {
			return errConfig
		}
		expected := ""
		if current.Revision != "" {
			expected = current.Revision
		}
		if err := GuardDeclaration(ctx, tx, key, current, source, revision, data); err != nil {
			return err
		}
		return tx.Put(ctx, store.Object{Key: key, Revision: revision, Payload: data}, expected)
	})
}

func (s *Server) readDeclaration(w http.ResponseWriter, r *http.Request, key store.Key, output any) bool {
	if s.Store == nil {
		writeAPIError(w, unavailableError("store is not configured"))
		return false
	}
	object, err := s.Store.Snapshot(r.Context(), key)
	if err != nil {
		s.writeStoreError(w, err)
		return false
	}
	if !requestGrant(r.Context()).visible(key.Kind, object.Payload) {
		denied(w)
		return false
	}
	if s.safeDeclaration(key, s.localGroup(), object.Payload) != nil {
		denied(w)
		return false
	}
	if err := json.Unmarshal(object.Payload, output); err != nil {
		writeAPIError(w, unavailableError("stored declaration is invalid"))
		return false
	}
	return true
}

func (s *Server) deleteDeclaration(
	w http.ResponseWriter,
	r *http.Request,
	permission string,
	key store.Key,
) {
	if _, ok := s.authorize(w, r, permission, key.Namespace, ""); !ok {
		return
	}
	s.deleteAuthorizedDeclaration(w, r, key)
}

func (s *Server) deleteAuthorizedDeclaration(w http.ResponseWriter, r *http.Request, key store.Key) {
	if s.Store == nil {
		writeAPIError(w, unavailableError("store is not configured"))
		return
	}
	ifMatch := r.Header.Get("If-Match")
	if ifMatch == "" {
		writeAPIError(w, preconditionError("If-Match is required for delete"))
		return
	}
	err := s.Store.Txn(r.Context(), func(tx store.Txn) error {
		current, err := DeclarationHead(r.Context(), tx, key)
		if err != nil {
			return err
		}
		if !requestGrant(r.Context()).visible(key.Kind, current.Payload) {
			return errScope
		}
		if current.Revision != ifMatch {
			return errPreconditionMismatch
		}
		if err := GuardDeclaration(r.Context(), tx, key, current, adminv1.Source{}, "", nil); err != nil {
			return err
		}
		if key.Kind == "PluginVersion" {
			refs, err := draftRefs(r.Context(), tx, key, requestGrant(r.Context()), s.localGroup())
			if err != nil {
				return err
			}
			delete(refs, "permissions")
			if len(refs) > 0 {
				return errInUse
			}
		}
		return tx.Delete(r.Context(), key, ifMatch)
	})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errConfig):
		writeAPIError(w, invalidArgumentError(errConfig.Error()))
	case errors.Is(err, errInUse):
		writeAPIError(w, &adminv1.APIError{Status: 409, Code: adminv1.ErrorConflict, Message: "plugin version in use"})
	case errors.Is(err, errScope):
		denied(w)
	case errors.Is(err, errPreconditionMismatch), errors.Is(err, store.ErrConflict):
		writeAPIError(w, preconditionError("If-Match does not match the current revision"))
	case errors.Is(err, store.ErrNotFound):
		writeAPIError(w, notFoundError("declaration"))
	case errors.Is(err, store.ErrNotSupported):
		writeAPIError(w, unavailableError("store is not configured"))
	default:
		writeAPIError(w, unavailableError(fmt.Sprintf("declaration store failure: %v", err)))
	}
}

func (s *Server) writeServiceError(w http.ResponseWriter, err error) {
	if apiErr, ok := errors.AsType[*adminv1.APIError](err); ok {
		writeAPIError(w, apiErr)
		return
	}
	s.writeStoreError(w, err)
}

// Only Entry, ModelRoute and BackendPool carry plugin mounts. Check the
// original document before typed decoding or auth normalization can drop keys.
func decodeMountDeclaration(w http.ResponseWriter, r *http.Request, output any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		writeAPIError(w, invalidArgumentError("invalid JSON request body"))
		return false
	}
	if err := configjson.ValidateFor(raw, output); err != nil {
		writeAPIError(w, invalidArgumentError(err.Error()))
		return false
	}
	if err := json.Unmarshal(raw, output); err != nil {
		writeAPIError(w, invalidArgumentError("invalid JSON request body"))
		return false
	}
	return true
}

func decodeJSON(w http.ResponseWriter, r *http.Request, output any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	if err := decoder.Decode(output); err != nil {
		writeAPIError(w, invalidArgumentError("invalid JSON request body"))
		return false
	}
	return true
}

func namespaceAndName(r *http.Request, nameKey string) (namespace, name string) {
	return normalizedNamespace(r.PathValue("ns")), r.PathValue(nameKey)
}

func normalizedNamespace(namespace string) string {
	if namespace == "" {
		return adminv1.DefaultNamespace
	}
	return namespace
}

func declarationName(key store.Key) string {
	if key.Kind == "PluginVersion" {
		if index := strings.LastIndex(key.Name, "@"); index > 0 {
			return key.Name[:index]
		}
	}
	return key.Name
}

func newRevision() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generate revision: %w", err)
	}
	return "rev-" + hex.EncodeToString(value[:]), nil
}

func invalidArgumentError(message string) *adminv1.APIError {
	return &adminv1.APIError{
		Code: adminv1.ErrorInvalidArgument, Message: message, Status: http.StatusBadRequest,
	}
}

func preconditionError(message string) *adminv1.APIError {
	return &adminv1.APIError{
		Code: adminv1.ErrorPreconditionMismatch, Message: message, Status: http.StatusPreconditionFailed,
	}
}

func notFoundError(resource string) *adminv1.APIError {
	return &adminv1.APIError{
		Code: adminv1.ErrorNotFound, Message: resource + " not found", Status: http.StatusNotFound,
	}
}

func unavailableError(message string) *adminv1.APIError {
	return &adminv1.APIError{
		Code: adminv1.ErrorUnavailable, Message: message, Status: http.StatusServiceUnavailable,
	}
}
