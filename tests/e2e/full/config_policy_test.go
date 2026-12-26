package full_test

import (
	"encoding/json"
	"strings"

	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

// The host fixture owns the schema and exact mount scopes independently
// of the process listening at each socket.
func developmentCatalog(entries []map[string]any) ([]byte, error) {
	for _, e := range entries {
		var properties string
		switch e["implementationId"] {
		case "example/rrl/v1", "example/rrl/v2", "example/admit/v1", "example/admit/v2":
			properties = `"namespace":{"type":"string","enum":["default"]},"maxRpm":{"type":"integer","minimum":1},"maxConcurrent":{"type":"integer","minimum":1},"leaseTtlMs":{"type":"integer","minimum":1}`
		case "example/stream-score/1", "example/stream-score/2":
			properties = `"preferredId":{"type":"string","enum":["a","b"]},"weight":{"type":"integer","minimum":1}`
		case "example/scorer/1", "example/pool-policy/1", "example/selector/1":
			properties = `"endpoint":{"type":"string"},"weight":{"type":"integer"}`
		case "example/picker/1":
			properties = `"mode":{"type":"string","enum":["highest"]}`
		case "example/demo-score/1":
			// Keep the plugin's independent warmup validation observable.
			properties = `"preferredId":{"type":"string"},"weight":{"type":"integer"},"optional":{"type":"boolean"},"extra":{"type":"boolean"}`
		default:
			continue
		}
		e["configSchema"] = json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` + properties + `}}`)
		e["sensitivePolicy"] = "deny"
		stages := e["stages"].([]string)
		scopes := make([]registry.MountScope, 0, len(stages))
		for _, stage := range stages {
			resource, prefix := "pool/pool-a", "pool-a-"
			if e["category"] == "l1" {
				resource, prefix = "route/chat/mock-gpt", "route-mock-gpt-"
			}
			scopes = append(scopes, registry.MountScope{Namespace: "default", ReleaseGroup: fullGroup, Resource: resource, Stage: stage, MountID: prefix + strings.ToLower(stage)})
		}
		e["configScopes"] = scopes
	}
	return json.Marshal(entries)
}
