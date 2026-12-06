// Package obsutil provides bounded async queues, redaction, and usage
// projections shared by builtin observers.
package obsutil

import (
	"encoding/json"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

var sensitiveKeys = map[string]struct{}{
	"authorization": {},
	"cookie":        {},
	"set-cookie":    {},
	"api_key":       {},
	"apikey":        {},
	"token":         {},
	"access_token":  {},
	"refresh_token": {},
	"password":      {},
	"secret":        {},
	"credential":    {},
	"body":          {},
	"request_body":  {},
	"response_body": {},
	"raw_body":      {},
	"prompt":        {},
	"messages":      {},
}

// RedactEvent returns a shallow-safe copy without secrets or high-cardinality
// private bodies. Unknown nested maps are walked one level deep.
func RedactEvent(event plugin.Event) plugin.Event {
	out := plugin.Event{
		ID:        event.ID,
		RequestID: event.RequestID,
		AttemptID: event.AttemptID,
		Type:      event.Type,
	}
	if event.Payload == nil {
		return out
	}
	out.Payload = redactMap(event.Payload)
	return out
}

func redactMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if isSensitiveKey(k) {
			out[k] = "[redacted]"
			continue
		}
		switch typed := v.(type) {
		case map[string]any:
			out[k] = redactMap(typed)
		case []any:
			out[k] = redactSlice(typed)
		case string:
			if looksLikeSecret(typed) {
				out[k] = "[redacted]"
			} else {
				out[k] = typed
			}
		default:
			out[k] = v
		}
	}
	return out
}

func redactSlice(in []any) []any {
	out := make([]any, len(in))
	for i, v := range in {
		switch typed := v.(type) {
		case map[string]any:
			out[i] = redactMap(typed)
		case string:
			if looksLikeSecret(typed) {
				out[i] = "[redacted]"
			} else {
				out[i] = typed
			}
		default:
			out[i] = v
		}
	}
	return out
}

func isSensitiveKey(key string) bool {
	_, ok := sensitiveKeys[strings.ToLower(strings.ReplaceAll(key, "-", "_"))]
	if ok {
		return true
	}
	lower := strings.ToLower(key)
	return strings.Contains(lower, "secret") ||
		strings.Contains(lower, "password") ||
		strings.Contains(lower, "authorization")
}

func looksLikeSecret(v string) bool {
	lower := strings.ToLower(v)
	return strings.HasPrefix(lower, "bearer ") ||
		strings.HasPrefix(lower, "sk-") ||
		strings.Contains(lower, "api_key=")
}

// UsageProjection is the stable per-attempt usage event shape.
type UsageProjection struct {
	EventID       string      `json:"eventId"`
	RequestID     string      `json:"requestId"`
	AttemptID     string      `json:"attemptId"`
	Namespace     string      `json:"namespace,omitempty"`
	EntryID       string      `json:"entryId,omitempty"`
	ExternalModel string      `json:"externalModel,omitempty"`
	UpstreamModel string      `json:"upstreamModel,omitempty"`
	PoolID        string      `json:"poolId,omitempty"`
	Result        string      `json:"result,omitempty"`
	ClientVisible bool        `json:"clientVisible"`
	Usage         *meta.Usage `json:"usage,omitempty"`
	Integrity     string      `json:"integrity,omitempty"`
}

// ParseUsageProjection extracts a usage projection from an event payload.
func ParseUsageProjection(event plugin.Event) (UsageProjection, bool) {
	if event.Type != "usage" && event.Type != "attempt.usage" {
		return UsageProjection{}, false
	}
	raw, err := json.Marshal(event.Payload)
	if err != nil {
		return UsageProjection{}, false
	}
	var proj UsageProjection
	if err := json.Unmarshal(raw, &proj); err != nil {
		return UsageProjection{}, false
	}
	if proj.EventID == "" {
		proj.EventID = event.ID
	}
	if proj.RequestID == "" {
		proj.RequestID = event.RequestID
	}
	if proj.AttemptID == "" {
		proj.AttemptID = event.AttemptID
	}
	if proj.Integrity == "" && proj.Usage != nil {
		proj.Integrity = string(proj.Usage.Availability)
	}
	return proj, proj.EventID != "" && proj.RequestID != "" && proj.AttemptID != ""
}

// ClientUsageEligible reports whether the attempt may contribute to client-facing usage.
// Failed attempts must never mix into client usage aggregates.
func ClientUsageEligible(proj UsageProjection) bool {
	if !proj.ClientVisible {
		return false
	}
	switch strings.ToLower(proj.Result) {
	case "failed", "error", "cancelled", "rejected":
		return false
	default:
		return true
	}
}
