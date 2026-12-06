package httpbatch_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/httpbatch"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestHTTPBatchSinkRedactsAndBoundsLatency(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		payloads []map[string]any
		calls    atomic.Int64
	)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		mu.Lock()
		payloads = append(payloads, decoded)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(srv.Close)

	inst, err := (httpbatch.Factory{Client: srv.Client()}).Create(context.Background(), []byte(
		`{"endpoint":"`+srv.URL+`","queueSize":8,"batchMax":2,"timeoutMs":500}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })
	obs := inst.(plugin.Observer)

	start := time.Now()
	ack, err := obs.ConsumeEvents(context.Background(), plugin.EventBatch{Events: []plugin.Event{{
		ID: "1", RequestID: "r", AttemptID: "a", Type: "access",
		Payload: map[string]any{
			"authorization": "Bearer super-secret",
			"path":          "/v1/chat/completions",
			"body":          `{"messages":[{"role":"user","content":"private"}]}`,
		},
	}, {
		ID: "2", RequestID: "r", AttemptID: "a", Type: "usage",
		Payload: map[string]any{
			"eventId": "2", "requestId": "r", "attemptId": "a",
			"result": "success", "clientVisible": true, "integrity": "reported",
		},
	}}})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if ack.Accepted != 2 || ack.Dropped != 0 {
		t.Fatalf("ack=%+v", ack)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("ConsumeEvents blocked on sink: %s", elapsed)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if calls.Load() >= 1 && inst.(interface{ Backlog() int64 }).Backlog() == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if calls.Load() < 1 {
		t.Fatal("expected HTTPS sink call")
	}
	stats := inst.(interface {
		CallCount() int64
		LastCallLatency() time.Duration
	})
	if stats.CallCount() < 1 {
		t.Fatal("missing call count")
	}
	if stats.LastCallLatency() <= 0 || stats.LastCallLatency() > time.Second {
		t.Fatalf("unexpected latency bound: %s", stats.LastCallLatency())
	}

	mu.Lock()
	defer mu.Unlock()
	raw, _ := json.Marshal(payloads)
	text := string(raw)
	if strings.Contains(text, "super-secret") || strings.Contains(text, "private") {
		t.Fatalf("redaction failed: %s", text)
	}
	if !strings.Contains(text, "[redacted]") {
		t.Fatalf("expected redacted markers: %s", text)
	}
}

func TestSlowSinkDropsWithoutBlocking(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() { close(started) })
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	inst, err := (httpbatch.Factory{Client: srv.Client()}).Create(context.Background(), []byte(
		`{"endpoint":"`+srv.URL+`","queueSize":1,"batchMax":1,"timeoutMs":5000}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })
	obs := inst.(plugin.Observer)

	if _, err := obs.ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{ID: "active", Type: "t"}},
	}); err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := obs.ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{ID: "queued", Type: "t"}},
	}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ack, err := obs.ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{ID: "dropped", Type: "t"}},
	})
	if err != nil {
		t.Fatalf("slow sink must not fail request path: %v", err)
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("drop path blocked")
	}
	if ack.Dropped != 1 {
		t.Fatalf("ack=%+v", ack)
	}
}

func TestUnavailableSinkCountedNotBlocking(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(srv.Close)

	inst, err := (httpbatch.Factory{Client: srv.Client()}).Create(context.Background(), []byte(
		`{"endpoint":"`+srv.URL+`","queueSize":4,"batchMax":1,"timeoutMs":200}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })

	ack, err := inst.(plugin.Observer).ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{ID: "1", Type: "t"}},
	})
	if err != nil || ack.Accepted != 1 {
		t.Fatalf("ack=%+v err=%v", ack, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if inst.(interface{ FailureCount() int64 }).FailureCount() >= 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("expected sink failure counter")
}
