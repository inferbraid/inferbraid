package telemetry

import (
	"encoding/json"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// RowsFromEvents maps terminal observer events into durable request log rows.
func RowsFromEvents(events []plugin.Event) []RequestLogRow {
	rows := make([]RequestLogRow, 0, len(events))
	for _, event := range events {
		if event.Type != "request.completed" && event.Type != "request.failed" {
			continue
		}
		row, ok := rowFromPayload(event)
		if ok {
			rows = append(rows, row)
		}
	}
	return rows
}

func rowFromPayload(event plugin.Event) (RequestLogRow, bool) {
	payload := event.Payload
	if len(payload) == 0 {
		return RequestLogRow{}, false
	}
	kind, _ := payload["event"].(string)
	if kind != "request.completed" && kind != "request.failed" {
		return RequestLogRow{}, false
	}
	completionMS := int64Field(payload, "tsUnixMs")
	if completionMS <= 0 {
		completionMS = time.Now().UTC().UnixMilli()
	}
	row := RequestLogRow{
		TSUnixMs:          completionMS,
		RequestID:         stringField(payload, "hostRequestId", event.RequestID),
		ReleaseGroup:      stringField(payload, "releaseGroup", ""),
		InstanceID:        stringField(payload, "instanceId", ""),
		Namespace:         stringField(payload, "namespace", ""),
		EntryID:           stringField(payload, "entryId", ""),
		RouteKey:          stringField(payload, "routeKey", ""),
		OperationID:       stringField(payload, "operationId", ""),
		PoolID:            stringField(payload, "poolId", ""),
		EndpointID:        stringField(payload, "endpointId", ""),
		Subject:           stringField(payload, "subject", ""),
		Listener:          stringField(payload, "listener", ""),
		Result:            stringField(payload, "result", ""),
		FailureKind:       stringField(payload, "failureKind", ""),
		AttemptFailures:   stringField(payload, "attemptFailures", ""),
		UsageAvailability: stringField(payload, "usageAvailability", string(meta.UsageMissing)),
		UsageSemantics:    stringField(payload, "usageSemantics", ""),
		StatusCode:        intField(payload, "status"),
		Attempts:          intField(payload, "attempts"),
		DurationMs:        int64Field(payload, "durationMs"),
		TTFTMs:            int64Field(payload, "ttftMs"),
		Stream:            boolField(payload, "stream"),
	}
	if row.Attempts <= 0 {
		row.Attempts = 1
	}
	row.InputTokens = tokenField(payload, "inputTokens")
	row.OutputTokens = tokenField(payload, "outputTokens")
	row.TotalTokens = tokenField(payload, "totalTokens")
	if raw, ok := payload["attemptFailures"]; ok {
		if encoded, err := json.Marshal(raw); err == nil {
			row.AttemptFailures = string(encoded)
		}
	}
	return row, true
}

func stringField(payload map[string]any, key, fallback string) string {
	if value, ok := payload[key].(string); ok && value != "" {
		return value
	}
	return fallback
}

func intField(payload map[string]any, key string) int {
	switch value := payload[key].(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		return 0
	}
}

func int64Field(payload map[string]any, key string) int64 {
	switch value := payload[key].(type) {
	case int:
		return int64(value)
	case int64:
		return value
	case float64:
		return int64(value)
	default:
		return 0
	}
}

func boolField(payload map[string]any, key string) bool {
	value, ok := payload[key].(bool)
	return ok && value
}

func tokenField(payload map[string]any, key string) *int64 {
	switch value := payload[key].(type) {
	case int64:
		out := value
		return &out
	case int:
		out := int64(value)
		return &out
	case float64:
		out := int64(value)
		return &out
	default:
		return nil
	}
}

// CompactFailuresJSON returns bounded JSON for attempt failure summaries. The
// result is always valid JSON; oversized summaries are rejected, not truncated.
func CompactFailuresJSON(items []map[string]string) string {
	if len(items) == 0 {
		return ""
	}
	if len(items) > 8 {
		items = items[:8]
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return ""
	}
	if len(raw) > 2048 {
		return ""
	}
	return string(raw)
}
