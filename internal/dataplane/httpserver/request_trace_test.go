package httpserver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

func TestEnrichTerminalEventUsesNotApplicableWithoutCapturedUsage(t *testing.T) {
	t.Parallel()
	event := enrichTerminalEvent(observerEvent{kind: requestCompleted}, &requestTrace{
		subject: "caller", endpointID: "endpoint-a",
	}, requestCompleted)
	if event.usage.Availability != meta.UsageNotApplicable {
		t.Fatalf("usage = %#v, want not_applicable", event.usage)
	}
	if event.subject != "caller" || event.endpointID != "endpoint-a" {
		t.Fatalf("event = %#v", event)
	}
	if !event.bounded() {
		t.Fatal("terminal event with redacted fields must be bounded")
	}
}

func TestBoundedRejectsOversizedAndInvalidFailureJSON(t *testing.T) {
	t.Parallel()
	base := observerEvent{kind: requestCompleted}
	if !base.bounded() {
		t.Fatal("baseline terminal event must be bounded")
	}
	oversized := base
	oversized.subject = strings.Repeat("x", maxObserverTextBytes+1)
	if oversized.bounded() {
		t.Error("oversized field must drop the whole event")
	}
	invalid := base
	invalid.attemptFailuresJSON = `[{"poolId":"a","failureKind":"timeout"}`
	if invalid.bounded() {
		t.Error("truncated failure JSON must drop the whole event")
	}
	tooMany := base
	items := make([]map[string]string, 9)
	for i := range items {
		items[i] = map[string]string{"poolId": "pool", "failureKind": "timeout"}
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	tooMany.attemptFailuresJSON = string(raw)
	if tooMany.bounded() {
		t.Error("more than 8 failure entries must drop the whole event")
	}
}

func TestAttemptFailuresJSONIsBoundedAndValid(t *testing.T) {
	t.Parallel()
	trace := &requestTrace{}
	for range 12 {
		trace.recordFailure("pool-a", "upstream_not_sent")
	}
	raw := trace.failuresJSON()
	var items []attemptFailureSummary
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		t.Fatalf("failure summary is not valid JSON: %v", err)
	}
	if len(items) != maxAttemptFailures {
		t.Fatalf("failure entries = %d, want %d", len(items), maxAttemptFailures)
	}
	event := observerEvent{kind: requestFailed, attemptFailuresJSON: raw}
	if !event.bounded() {
		t.Fatal("bounded compact failure JSON must be accepted")
	}
}
