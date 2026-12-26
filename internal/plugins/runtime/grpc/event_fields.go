package grpccarrier

import "github.com/inferbraid/inferbraid/sdk/go/meta"

// Rebuild the wire payload even if a caller supplies a host telemetry event.
// Never serialize arbitrary maps, nested objects or custom marshalers.
func externalEventFields(src map[string]any) map[string]any {
	out := make(map[string]any, min(len(src), 32))
	for key, value := range src {
		switch key {
		case "event", "namespace", "entryId", "poolId", "hostRequestId", "listener", "result", "failureKind", "releaseGroup", "routeKey", "operationId", "endpointId", "usageAvailability", "usageSemantics", "attemptId":
			if s, ok := value.(string); ok && len(s) <= 256 {
				out[key] = s
			}
		case "status", "durationMs", "tsUnixMs", "attempts", "ttftMs", "inputTokens", "outputTokens", "totalTokens":
			switch value.(type) {
			case int, int64:
				out[key] = value
			}
		case "clientVisible", "stream":
			if b, ok := value.(bool); ok {
				out[key] = b
			} else if s, ok := value.(string); ok && key == "stream" && s == "sse" {
				out[key] = s
			}
		case "usage":
			if u, ok := value.(meta.Usage); ok {
				out[key] = u
			}
		case "attemptFailures":
			if items, ok := value.([]any); ok && len(items) <= 8 {
				failures := make([]map[string]string, 0, len(items))
				for _, item := range items {
					entry, _ := item.(map[string]any)
					pool, pok := entry["poolId"].(string)
					kind, kok := entry["failureKind"].(string)
					if pok && kok && len(pool) <= 256 && len(kind) <= 256 {
						failures = append(failures, map[string]string{"poolId": pool, "failureKind": kind})
					}
				}
				out[key] = failures
			}
		}
	}
	return out
}
