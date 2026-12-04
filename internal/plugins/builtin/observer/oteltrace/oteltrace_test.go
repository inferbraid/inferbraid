package oteltrace_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/oteltrace"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestOTELTraceExportAndRedaction(t *testing.T) {
	t.Parallel()

	var calls atomic.Int64
	var lastBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		lastBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	inst, err := (oteltrace.Factory{Client: srv.Client()}).Create(context.Background(), []byte(
		`{"endpoint":"`+srv.URL+`/v1/traces","queueSize":8,"timeoutMs":300}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })

	start := time.Now()
	ack, err := inst.(plugin.Observer).ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{
			ID: "span-1", RequestID: "req-1", AttemptID: "att-1", Type: "usage",
			Payload: map[string]any{
				"eventId": "span-1", "requestId": "req-1", "attemptId": "att-1",
				"result": "success", "clientVisible": true,
				"externalModel": "gpt", "upstreamModel": "llama",
				"authorization": "Bearer leak",
			},
		}},
	})
	if err != nil || ack.Accepted != 1 {
		t.Fatalf("ack=%+v err=%v", ack, err)
	}
	if time.Since(start) > 150*time.Millisecond {
		t.Fatal("OTLP export blocked request path")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= 1 && inst.(interface{ Backlog() int64 }).Backlog() == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if calls.Load() < 1 {
		t.Fatal("expected OTLP call")
	}
	if strings.Contains(lastBody, "Bearer leak") {
		t.Fatalf("secret leaked into OTLP payload: %s", lastBody)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(lastBody), &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["resourceSpans"]; !ok {
		t.Fatalf("missing resourceSpans: %s", lastBody)
	}
	lat := inst.(interface{ LastExportLatency() time.Duration }).LastExportLatency()
	if lat <= 0 || lat > time.Second {
		t.Fatalf("latency bound violated: %s", lat)
	}
}

func TestOTELUnavailableSinkDoesNotErrorRequest(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)

	inst, err := (oteltrace.Factory{Client: srv.Client()}).Create(context.Background(), []byte(
		`{"endpoint":"`+srv.URL+`","queueSize":4,"timeoutMs":200}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })

	ack, err := inst.(plugin.Observer).ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{ID: "1", RequestID: "r", Type: "access"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ack.Accepted != 1 {
		t.Fatalf("ack=%+v", ack)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if inst.(interface{ FailureCount() int64 }).FailureCount() >= 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("expected export failure")
}
