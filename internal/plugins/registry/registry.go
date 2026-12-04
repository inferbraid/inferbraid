// Package registry manages immutable builtin plugin factories.
package registry

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"sync"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Registry holds immutable plugin factories keyed by name@version.
type Registry struct {
	mu        sync.RWMutex
	factories map[string]plugin.Factory
	schemas   map[string]schema
	states    map[string]StateFormat
}

// StateFormat describes the persistent state understood by one immutable
// plugin implementation. Compatible lists older formats the implementation
// can continue using during an overlap window.
type StateFormat struct {
	Current    string
	Compatible []string
}

// StateFormatProvider is implemented by stateful factories.
type StateFormatProvider interface {
	StateFormat() string
	CompatibleStateFormats() []string
}

// New returns an empty registry.
func New() *Registry {
	return &Registry{
		factories: make(map[string]plugin.Factory),
		schemas:   make(map[string]schema),
		states:    make(map[string]StateFormat),
	}
}

// Register adds a factory. Duplicate keys are rejected.
func (r *Registry) Register(f plugin.Factory) error {
	if f == nil {
		return fmt.Errorf("registry: nil factory")
	}
	m := f.Manifest()
	if m.Name == "" || m.Version == "" {
		return fmt.Errorf("registry: factory missing name/version")
	}
	if err := validateManifest(m); err != nil {
		return fmt.Errorf("registry: plugin %s: %w", m.Key(), err)
	}
	parsedSchema, err := parseSchema(m.ConfigSchema)
	if err != nil {
		return fmt.Errorf("registry: plugin %s config schema: %w", m.Key(), err)
	}
	var state *StateFormat
	if provider, ok := f.(StateFormatProvider); ok {
		current := provider.StateFormat()
		if current == "" {
			return fmt.Errorf("registry: plugin %s state format is empty", m.Key())
		}
		state = &StateFormat{
			Current:    current,
			Compatible: append([]string(nil), provider.CompatibleStateFormats()...),
		}
	}
	key := m.Key()
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.factories[key]; exists {
		return fmt.Errorf("registry: duplicate plugin %s", key)
	}
	r.factories[key] = f
	if parsedSchema != nil {
		r.schemas[key] = parsedSchema
	}
	if state != nil {
		r.states[key] = *state
	}
	return nil
}

// Get returns a factory by name@version.
func (r *Registry) Get(key string) (plugin.Factory, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	f, ok := r.factories[key]
	return f, ok
}

// List returns all registered manifests sorted by key insertion order is not guaranteed.
func (r *Registry) List() []plugin.Manifest {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]plugin.Manifest, 0, len(r.factories))
	for _, f := range r.factories {
		out = append(out, f.Manifest())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

// ValidateConfig checks a mount configuration against the factory's declared
// JSON schema. An empty schema accepts any valid JSON value.
func (r *Registry) ValidateConfig(key string, raw []byte) error {
	r.mu.RLock()
	_, exists := r.factories[key]
	s := r.schemas[key]
	r.mu.RUnlock()
	if !exists {
		return fmt.Errorf("registry: plugin %s not found", key)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = []byte(`{}`)
	}
	var value any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return fmt.Errorf("registry: invalid plugin config JSON: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errorsIsEOF(err) {
		if err == nil {
			return fmt.Errorf("registry: invalid plugin config JSON: multiple values")
		}
		return fmt.Errorf("registry: invalid plugin config JSON: %w", err)
	}
	if s == nil {
		return nil
	}
	if err := s.validate("$", value); err != nil {
		return fmt.Errorf("registry: invalid plugin config: %w", err)
	}
	return nil
}

// ValidateStateCompatibility rejects replacing a stateful implementation
// unless the replacement explicitly accepts the old format. Stateless
// implementations are mutually compatible.
func (r *Registry) ValidateStateCompatibility(oldKey, replacementKey string) error {
	r.mu.RLock()
	_, oldExists := r.factories[oldKey]
	_, replacementExists := r.factories[replacementKey]
	oldFormat, oldStateful := r.states[oldKey]
	replacementFormat, replacementStateful := r.states[replacementKey]
	r.mu.RUnlock()
	if !oldExists {
		return fmt.Errorf("registry: plugin %s not found", oldKey)
	}
	if !replacementExists {
		return fmt.Errorf("registry: plugin %s not found", replacementKey)
	}
	if !oldStateful && !replacementStateful {
		return nil
	}
	if oldStateful != replacementStateful {
		return fmt.Errorf("registry: stateful/stateless transition from %s to %s is incompatible", oldKey, replacementKey)
	}
	if oldFormat.Current == replacementFormat.Current || containsString(replacementFormat.Compatible, oldFormat.Current) {
		return nil
	}
	return fmt.Errorf(
		"registry: plugin %s state format %q is incompatible with %s format %q",
		replacementKey,
		replacementFormat.Current,
		oldKey,
		oldFormat.Current,
	)
}

// MustRegister panics on registration failure; intended for builtin init paths.
func (r *Registry) MustRegister(f plugin.Factory) {
	if err := r.Register(f); err != nil {
		panic(err)
	}
}

func validateManifest(m plugin.Manifest) error {
	if !knownCategory(m.Category) {
		return fmt.Errorf("unknown category %q", m.Category)
	}
	if m.Runtime == "" {
		return fmt.Errorf("runtime is required")
	}
	if len(m.Stages) == 0 {
		return fmt.Errorf("at least one stage is required")
	}
	seen := make(map[string]struct{}, len(m.Stages))
	for _, stage := range m.Stages {
		if _, ok := seen[stage]; ok {
			return fmt.Errorf("duplicate stage %q", stage)
		}
		seen[stage] = struct{}{}
		if !stageBelongsToCategory(m.Category, stage) {
			return fmt.Errorf("stage %q is invalid for category %q", stage, m.Category)
		}
		if !plugin.CarrierSupportsStage(m.Runtime, m.Category, stage) {
			return fmt.Errorf("stage %q is unsupported by runtime %q", stage, m.Runtime)
		}
	}
	return nil
}

func knownCategory(category plugin.Category) bool {
	switch category {
	case plugin.CategoryProtocol, plugin.CategoryAuth, plugin.CategoryL1,
		plugin.CategoryL2, plugin.CategoryTransform, plugin.CategoryObserver,
		plugin.CategoryMetricsCollector, plugin.CategoryStore,
		plugin.CategoryUpstreamExecutor:
		return true
	default:
		return false
	}
}

func stageBelongsToCategory(category plugin.Category, stage string) bool {
	switch category {
	case plugin.CategoryProtocol:
		return oneOf(stage, plugin.StageIdentify, plugin.StageDecode, plugin.StageEncode,
			plugin.StageEncodeUpstream, plugin.StageDecodeUpstream)
	case plugin.CategoryAuth:
		return oneOf(stage, plugin.StageAuthenticate, plugin.StageVerify, plugin.StageEnrich)
	case plugin.CategoryL1:
		return oneOf(stage, plugin.StageRequestAdmit, plugin.StageMatch, plugin.StageFilter,
			plugin.StageSelect, plugin.StageAdmit, plugin.StageFailover,
			plugin.StageRenewLease, plugin.StageReleaseLease, plugin.StageOnFinish)
	case plugin.CategoryL2:
		return oneOf(stage, plugin.StageFilter, plugin.StageScore, plugin.StagePick,
			plugin.StagePostSchedule, plugin.StageRenewLease, plugin.StageReleaseLease,
			plugin.StageOnFinish)
	case plugin.CategoryTransform:
		return oneOf(stage, plugin.StagePreRoute, plugin.StageUpstream, plugin.StageResponse)
	case plugin.CategoryObserver:
		return stage == plugin.StageConsumeEvents
	case plugin.CategoryMetricsCollector:
		return stage == plugin.StageCollectSignals
	case plugin.CategoryStore:
		return false
	case plugin.CategoryUpstreamExecutor:
		return stage == plugin.StageExecute
	default:
		return false
	}
}

func oneOf(value string, choices ...string) bool {
	return slices.Contains(choices, value)
}

type schema interface {
	validate(path string, value any) error
}

type jsonSchema struct {
	Type                 string                 `json:"type"`
	Properties           map[string]*jsonSchema `json:"properties"`
	Required             []string               `json:"required"`
	AdditionalProperties *bool                  `json:"additionalProperties"`
	Items                *jsonSchema            `json:"items"`
	Enum                 []any                  `json:"enum"`
	Minimum              *float64               `json:"minimum"`
	Maximum              *float64               `json:"maximum"`
	MinLength            *int                   `json:"minLength"`
	MinItems             *int                   `json:"minItems"`
}

func parseSchema(raw string) (schema, error) {
	if raw == "" {
		return nil, nil
	}
	var s jsonSchema
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); !errorsIsEOF(err) {
		if err == nil {
			return nil, fmt.Errorf("multiple schema values")
		}
		return nil, err
	}
	if s.Type == "" {
		return nil, fmt.Errorf("type is required")
	}
	if err := s.check("$"); err != nil {
		return nil, err
	}
	return &s, nil
}

func (s *jsonSchema) check(path string) error {
	switch s.Type {
	case "object", "array", "string", "integer", "number", "boolean", "null":
	default:
		return fmt.Errorf("%s: unsupported type %q", path, s.Type)
	}
	for name, child := range s.Properties {
		if child == nil {
			return fmt.Errorf("%s.properties.%s: null schema", path, name)
		}
		if err := child.check(path + ".properties." + name); err != nil {
			return err
		}
	}
	if s.Items != nil {
		return s.Items.check(path + ".items")
	}
	return nil
}

func (s *jsonSchema) validate(path string, value any) error {
	if len(s.Enum) > 0 && !enumContains(s.Enum, value) {
		return fmt.Errorf("%s is not an allowed value", path)
	}
	switch s.Type {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", path)
		}
		for _, name := range s.Required {
			if _, ok := object[name]; !ok {
				return fmt.Errorf("%s.%s is required", path, name)
			}
		}
		for name, field := range object {
			child, known := s.Properties[name]
			if !known {
				if s.AdditionalProperties != nil && !*s.AdditionalProperties {
					return fmt.Errorf("%s.%s is not allowed", path, name)
				}
				continue
			}
			if err := child.validate(path+"."+name, field); err != nil {
				return err
			}
		}
	case "array":
		array, ok := value.([]any)
		if !ok {
			return fmt.Errorf("%s must be an array", path)
		}
		if s.MinItems != nil && len(array) < *s.MinItems {
			return fmt.Errorf("%s must contain at least %d items", path, *s.MinItems)
		}
		if s.Items != nil {
			for index, item := range array {
				if err := s.Items.validate(fmt.Sprintf("%s[%d]", path, index), item); err != nil {
					return err
				}
			}
		}
	case "string":
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("%s must be a string", path)
		}
		if s.MinLength != nil && len(text) < *s.MinLength {
			return fmt.Errorf("%s must have at least %d bytes", path, *s.MinLength)
		}
	case "integer", "number":
		number, ok := value.(json.Number)
		if !ok {
			return fmt.Errorf("%s must be a %s", path, s.Type)
		}
		n, err := number.Float64()
		if err != nil || (s.Type == "integer" && !isInteger(number.String())) {
			return fmt.Errorf("%s must be a %s", path, s.Type)
		}
		if s.Minimum != nil && n < *s.Minimum {
			return fmt.Errorf("%s must be at least %v", path, *s.Minimum)
		}
		if s.Maximum != nil && n > *s.Maximum {
			return fmt.Errorf("%s must be at most %v", path, *s.Maximum)
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s must be a boolean", path)
		}
	case "null":
		if value != nil {
			return fmt.Errorf("%s must be null", path)
		}
	}
	return nil
}

func enumContains(values []any, value any) bool {
	encoded, err := json.Marshal(value)
	if err != nil {
		return false
	}
	for _, candidate := range values {
		want, err := json.Marshal(candidate)
		if err == nil && bytes.Equal(encoded, want) {
			return true
		}
	}
	return false
}

func isInteger(value string) bool {
	for _, r := range value {
		if r == '.' || r == 'e' || r == 'E' {
			return false
		}
	}
	return true
}

func containsString(values []string, want string) bool {
	return slices.Contains(values, want)
}

func errorsIsEOF(err error) bool {
	return errors.Is(err, io.EOF)
}
