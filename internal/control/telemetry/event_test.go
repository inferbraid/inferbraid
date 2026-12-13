package telemetry_test

import (
	"testing"

	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestRowsFromEventsTerminalOnly(t *testing.T) {
	t.Parallel()
	rows := telemetry.RowsFromEvents([]plugin.Event{{
		Type: "request.completed",
		Payload: map[string]any{
			"event": "request.completed", "hostRequestId": "req-1", "namespace": "default",
			"routeKey": "gpt-4o", "status": 200, "result": "completed", "durationMs": 42,
			"usageAvailability": "reported", "inputTokens": int64(3),
		},
	}, {
		Type: "usage",
	}})
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].RequestID != "req-1" || rows[0].RouteKey != "gpt-4o" {
		t.Fatalf("row = %#v", rows[0])
	}
}
