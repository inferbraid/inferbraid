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

func TestAccessLogRedactsSecrets(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	inst, err := (accesslog.Factory{Writer: &buf}).Create(context.Background(), []byte(`{"queueSize":8}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })

	_, err = inst.(plugin.Observer).ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{
			ID: "1", RequestID: "r", AttemptID: "a", Type: "access",
			Payload: map[string]any{
				"authorization": "Bearer abc",
				"path":          "/v1/models",
				"apiKey":        "secret-key",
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
	if strings.Contains(text, "Bearer abc") || strings.Contains(text, "secret-key") {
		t.Fatalf("secrets leaked: %s", text)
	}
	if !strings.Contains(text, "[redacted]") {
		t.Fatalf("missing redaction: %s", text)
	}
	if !strings.Contains(text, "/v1/models") {
		t.Fatalf("safe fields should remain: %s", text)
	}
}
