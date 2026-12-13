package httpserver

import (
	"encoding/json"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

type attemptFailureSummary struct {
	PoolID      string `json:"poolId"`
	FailureKind string `json:"failureKind"`
}

// requestTrace accumulates one request's redacted observer summary on the
// request stack before terminal projection.
type requestTrace struct {
	subject       string
	releaseGroup  string
	routeKey      string
	operationID   string
	endpointID    string
	stream        bool
	ttftMs        int64
	usage         meta.Usage
	usageCaptured bool
	failures      []attemptFailureSummary
}

func (t *requestTrace) recordFailure(poolID, failureKind string) {
	if t == nil || len(t.failures) >= maxAttemptFailures {
		return
	}
	t.failures = append(t.failures, attemptFailureSummary{
		PoolID: poolID, FailureKind: failureKind,
	})
}

func (t *requestTrace) captureUsage(usage meta.Usage) {
	if t == nil {
		return
	}
	t.usage, t.usageCaptured = usage, true
}

func (t *requestTrace) captureFirstToken(latencyMs int64, stream bool) {
	if t == nil {
		return
	}
	t.ttftMs = latencyMs
	t.stream = t.stream || stream
}

// failuresJSON always returns valid compact JSON or an empty string. Oversized
// projections are rejected by observerEvent.bounded(), never truncated.
func (t *requestTrace) failuresJSON() string {
	if t == nil || len(t.failures) == 0 {
		return ""
	}
	items := make([]attemptFailureSummary, 0, len(t.failures))
	for _, item := range t.failures {
		items = append(items, item)
		if len(items) >= maxAttemptFailures {
			break
		}
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return ""
	}
	return string(raw)
}

func enrichTerminalEvent(event observerEvent, trace *requestTrace, kind string) observerEvent {
	if trace == nil || (kind != requestCompleted && kind != requestFailed) {
		return event
	}
	event.subject = trace.subject
	event.releaseGroup = trace.releaseGroup
	event.routeKey = trace.routeKey
	event.operationID = trace.operationID
	event.endpointID = trace.endpointID
	event.ttftMs = trace.ttftMs
	event.stream = trace.stream
	event.attemptFailuresJSON = trace.failuresJSON()
	if trace.usageCaptured {
		event.usage = trace.usage
	} else {
		event.usage = meta.Usage{Availability: meta.UsageNotApplicable}
	}
	return event
}

func decodeAttemptFailuresJSON(raw string) any {
	if raw == "" || !validAttemptFailures(raw) {
		return nil
	}
	var out any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}
