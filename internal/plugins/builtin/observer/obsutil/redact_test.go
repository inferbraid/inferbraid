package obsutil_test

import (
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/obsutil"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestRedactEventRemovesSecretsAndBodies(t *testing.T) {
	t.Parallel()
	out := obsutil.RedactEvent(plugin.Event{
		ID: "1", Type: "access",
		Payload: map[string]any{
			"authorization": "Bearer x",
			"path":          "/ok",
			"body":          "private",
		},
	})
	if out.Payload["authorization"] != "[redacted]" || out.Payload["body"] != "[redacted]" {
		t.Fatalf("%v", out.Payload)
	}
	if out.Payload["path"] != "/ok" {
		t.Fatal("safe field removed")
	}
}

func TestFailedAttemptsExcludedFromClientUsage(t *testing.T) {
	t.Parallel()
	tok := int64(5)
	proj, ok := obsutil.ParseUsageProjection(plugin.Event{
		ID: "e", RequestID: "r", AttemptID: "a", Type: "usage",
		Payload: map[string]any{
			"eventId": "e", "requestId": "r", "attemptId": "a",
			"result": "failed", "clientVisible": true,
			"usage": meta.Usage{Availability: meta.UsageReported, TotalTokens: &tok},
		},
	})
	if !ok {
		t.Fatal("parse")
	}
	if obsutil.ClientUsageEligible(proj) {
		t.Fatal("failed attempts must not count as client usage")
	}
}
