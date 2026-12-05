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

	release := make(chan struct{})
	inst, err := (accesslog.Factory{Writer: &blockingWriter{release: release}}).Create(
		context.Background(), []byte(`{"queueSize":1,"workers":1}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		close(release)
		_ = inst.Close(context.Background())
	})
	observer := inst.(plugin.Observer)
	for i := range 3 {
		ack, err := observer.ConsumeEvents(context.Background(), plugin.EventBatch{Events: []plugin.Event{{
			ID: string(rune('a' + i)), Type: "request.completed",
			Payload: map[string]any{"event": "request.completed", "status": 200},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		if i == 2 && ack.Dropped != 1 {
			t.Fatalf("ack = %+v", ack)
		}
	}
	if got := inst.(interface{ DroppedCount() int64 }).DroppedCount(); got < 1 {
		t.Fatalf("dropped = %d", got)
	}
}

type blockingWriter struct {
	release chan struct{}
	once    bool
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	if !w.once {
		w.once = true
		<-w.release
	}
	return len(p), nil
}
