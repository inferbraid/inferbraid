package accesslog_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/accesslog"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestAccessLogUsesNormalizedWhitelistedFields(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	inst, err := (accesslog.Factory{Writer: &buf}).Create(context.Background(), []byte(`{"queueSize":8}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })

	_, err = inst.(plugin.Observer).ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{
			ID: "1", RequestID: "r", AttemptID: "a", Type: "request.completed",
			Payload: map[string]any{
				"event":         "request.completed",
				"entryId":       "chat",
				"routeKey":      "model-a",
				"status":        200,
				"durationMs":    12,
				"host":          "caller.example.test",
				"path":          "/v1/chat/completions",
				"authorization": "Bearer abc",
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if inst.(interface{ WriteCount() int64 }).WriteCount() >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	text := buf.String()
	if text == "" {
		t.Fatal("expected log line")
	}
	for _, forbidden := range []string{"Bearer abc", "caller.example.test", "/v1/chat/completions"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("unexpected raw field %q in %s", forbidden, text)
		}
	}
	for _, want := range []string{"request.completed", "chat", "model-a", "200"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing normalized field %q in %s", want, text)
		}
	}
}

func TestAccessLogDropsWhenQueueFull(t *testing.T) {
	t.Parallel()

	writer := &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	inst, err := (accesslog.Factory{Writer: writer}).Create(
		context.Background(), []byte(`{"queueSize":1,"workers":1}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		close(writer.release)
		_ = inst.Close(context.Background())
	})
	observer := inst.(plugin.Observer)
	consume := func(id string, want plugin.EventAck) {
		t.Helper()
		ack, err := observer.ConsumeEvents(context.Background(), plugin.EventBatch{Events: []plugin.Event{{
			ID: id, Type: "request.completed",
			Payload: map[string]any{"event": "request.completed", "status": 200},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if ack != want {
			t.Fatalf("%s ack = %+v, want %+v", id, ack, want)
		}
	}

	consume("in-flight", plugin.EventAck{Accepted: 1})
	select {
	case <-writer.started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not dequeue the first event")
	}
	consume("queued", plugin.EventAck{Accepted: 1})
	consume("overflow", plugin.EventAck{Dropped: 1})
	if got := inst.(interface{ DroppedCount() int64 }).DroppedCount(); got != 1 {
		t.Fatalf("dropped = %d, want 1", got)
	}
}

type blockingWriter struct {
	started chan struct{}
	release chan struct{}
	once    bool
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	if !w.once {
		w.once = true
		close(w.started)
		<-w.release
	}
	return len(p), nil
}
