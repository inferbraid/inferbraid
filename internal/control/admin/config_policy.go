package admin

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"

	api "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/api/configjson"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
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

func schemaPolicy(key, raw string) (string, string) {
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

func safeValue(v any, depth int, budget *int) bool {
	(*budget)--
	if depth > 8 || *budget < 0 {
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		for k, v := range x {
			key := strings.ToLower(k)
			if len(k) > 128 || strings.HasPrefix(k, "$") || strings.ContainsAny(k, "<>") || !safeValue(v, depth+1, budget) {
				return false
			}
			for _, bad := range []string{"secret", "password", "authorization", "credential", "privatekey", "apikey", "api_key", "token", "script", "component"} {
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

func safeDeclaration(kind string, raw []byte) error {
	switch kind {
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
			return errConfig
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
