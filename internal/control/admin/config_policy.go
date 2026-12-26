package admin

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/api/configjson"
	"github.com/inferbraid/inferbraid/internal/control/compiler"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	grpccarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

var errConfig = errors.New("plugin configuration is not approved")

// Approval is tied to the host's compiled schemas. Registering an arbitrary
// carrier or supplying a manifest with the same key cannot approve a schema.
var approvedRegistry = sync.OnceValue(func() *registry.Registry {
	r := registry.New()
	if builtin.RegisterAll(r) != nil {
		return nil
	}
	return r
})

func schemaPolicy(key, raw string) (status, policy string) {
	if strings.TrimSpace(raw) == "" {
		return "missing", "unknown"
	}
	if len(raw) > 16384 || configjson.Validate([]byte(raw)) != nil {
		return "invalid", "unknown"
	}
	var schema map[string]any
	if json.Unmarshal([]byte(raw), &schema) != nil || schema["type"] != "object" {
		return "invalid", "unknown"
	}
	if r := approvedRegistry(); r != nil {
		if factory, ok := r.Get(key); ok && factory.Manifest().ConfigSchema == raw {
			switch key {
			case "weighted@builtin", "failover@builtin", "telemetry@builtin", "openai-chat@builtin", "healthy@builtin", "pick@builtin", "engine-load@builtin", "least-request@builtin", "least-latency@builtin", "gpu-usage@builtin", "prefix-cache@builtin", "request-quota@builtin", "session-sticky@builtin", "openai-responses@builtin", "openai-embeddings@builtin", "anthropic-messages@builtin", "rerank@builtin", "gemini@builtin":
				return "approved", "deny"
			}
		}
	}
	return "unapproved", "unknown"
}

var normalizeSensitiveKey = strings.NewReplacer("-", "", "_", "", ".", "")

func safeValue(v any, depth int, budget *int) bool {
	(*budget)--
	if depth > 8 || *budget < 0 {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		for k, v := range x {
			key := normalizeSensitiveKey.Replace(strings.ToLower(k))
			if len(k) > 128 || strings.HasPrefix(k, "$") || strings.ContainsAny(k, "<>") || !safeValue(v, depth+1, budget) {
				return false
			}
			for _, bad := range []string{"secret", "password", "authorization", "credential", "privatekey", "apikey", "accesskey", "signingkey", "bearer", "token", "script", "component"} {
				if strings.Contains(key, bad) {
					return false
				}
			}
		}
	case []any:
		for _, v := range x {
			if !safeValue(v, depth+1, budget) {
				return false
			}
		}
	case string:
		return len(x) <= 512 && !strings.ContainsAny(x, "<>\r\n") && !strings.Contains(strings.ToLower(x), "javascript:") && !strings.Contains(strings.ToLower(x), "bearer ")
	}
	return true
}

func (s *Server) safeDeclaration(key store.Key, group string, raw []byte) error {
	switch key.Kind {
	case "Entry", "ModelRoute", "BackendPool":
	default:
		return nil
	}
	return mounts(raw, func(path string, m api.PluginMount) error {
		if len(m.Config) > 16384 {
			return errConfig
		}
		if len(m.Config) == 0 {
			return nil
		}
		if path == "primaryAuth" && m.Active == "api-key@builtin" {
			// Only the dedicated, normalized write-only API key path can persist hashes.
			var fields map[string]json.RawMessage
			if json.Unmarshal(m.Config, &fields) != nil {
				return errConfig
			}
			for k := range fields {
				if !authConfigFields[m.Active][k] {
					return errConfig
				}
			}
			return nil
		}
		var fields map[string]any
		if configjson.Validate(m.Config) != nil || json.Unmarshal(m.Config, &fields) != nil || fields == nil {
			return errConfig
		}

		budget := 256
		if !safeValue(fields, 0, &budget) {
			return errConfig
		}
		r := approvedRegistry()
		if r == nil {
			return errConfig
		}
		f, ok := r.Get(m.Active)
		if !ok {
			return s.validateExternalConfig(key, group, raw, path, m, fields)
		}
		status, _ := schemaPolicy(m.Active, f.Manifest().ConfigSchema)
		if status != "approved" || r.ValidateConfig(m.Active, m.Config) != nil {
			return errConfig
		}
		if aliases, ok := fields["modelAliases"].(map[string]any); ok {
			for _, v := range aliases {
				if _, ok := v.(string); !ok {
					return errConfig
				}
			}
		}
		if weights, ok := fields["weights"].(map[string]any); ok {
			for _, v := range weights {
				if _, ok := v.(float64); !ok {
					return errConfig
				}
			}
		}
		return nil
	})
}

// External configuration is data only. Restrict it to closed scalar schemas
// installed by the host. Never use a plugin callback as an approval oracle.
func (s *Server) validateExternalConfig(key store.Key, group string, raw []byte, path string, m api.PluginMount, fields map[string]any) error {
	if s.Registry == nil || group == "" || key.Namespace == "" || key.Name == "" || m.Carrier != "" && m.Carrier != "grpc" {
		return errConfig
	}
	factory, _ := s.Registry.Get(m.Active)
	f, ok := factory.(*grpccarrier.ProtobufFactory)
	if !ok {
		return errConfig
	}
	manifest := f.Manifest()
	if !closedExternalSchema(manifest.ConfigSchema) {
		return errConfig
	}
	if ns, exists := fields["namespace"]; exists && ns != key.Namespace {
		return errConfig
	}
	field, suffix, ok := strings.Cut(path, "[")
	index, err := strconv.Atoi(strings.TrimSuffix(suffix, "]"))
	if !ok || err != nil || index < 0 {
		return errConfig
	}
	var entry string
	var stage string
	switch key.Kind {
	case "ModelRoute":
		var route struct {
			EntryID string
			Spec    struct{ RouteKey, Model string }
		}
		if manifest.Category != "l1" || json.Unmarshal(raw, &route) != nil || route.EntryID == "" {
			return errConfig
		}
		entry = route.EntryID
		if route.Spec.RouteKey != "" {
			key.Name = route.Spec.RouteKey
		} else if route.Spec.Model != "" {
			key.Name = route.Spec.Model
		}
		stage = map[string]string{"requestAdmitPipeline": "RequestAdmit", "l1Pipeline.match": "Match", "l1Pipeline.filter": "Filter", "l1Pipeline.select": "Select", "l1Pipeline.admit": "Admit", "l1Pipeline.failover": "Failover"}[field]
	case "BackendPool":
		if manifest.Category != "l2" {
			return errConfig
		}
		stage = map[string]string{"l2Pipeline.filter": "Filter", "l2Pipeline.score": "Score", "l2Pipeline.pick": "Pick", "l2Pipeline.postSchedule": "PostSchedule"}[field]
	}
	config := m.Config
	if stage == "Score" {
		config, err = compiler.ScoreConfig(config)
		if err != nil {
			return errConfig
		}
	}
	if stage == "" || s.Registry.ValidateConfig(m.Active, config) != nil || !f.ApprovesDraft(compiler.PipelineScope(key.Namespace, group, key.Name, entry, stage, index, m), config) {
		return errConfig
	}
	return nil
}

func closedExternalSchema(raw string) bool {
	if raw == "" || len(raw) > 16384 || configjson.Validate([]byte(raw)) != nil {
		return false
	}
	var schema struct {
		Type                 string
		AdditionalProperties *bool
		Properties           map[string]struct{ Type string }
	}
	if json.Unmarshal([]byte(raw), &schema) != nil || schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties || len(schema.Properties) > 64 {
		return false
	}
	for _, prop := range schema.Properties {
		switch prop.Type {
		case "string", "number", "integer", "boolean":
		default:
			return false
		}
	}
	return true
}
