package httpserver_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type nativeCase struct{ operation, path, body string }

func (c nativeCase) run(t *testing.T, payload string, stream bool, status int) meta.Usage {
	t.Helper()
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
		} else {
			w.Header().Set("Content-Type", "application/json")
		}
		_, _ = io.WriteString(w, payload)
	}))
	defer up.Close()
	obs := &recordingObserver{events: make(chan plugin.Event, 32)}
	s := readinessServer(t, readinessOptions{operation: c.operation, upstream: up.URL, observer: obs, caps: map[string]string{"streaming": "true"}})
	req := httptest.NewRequestWithContext(t.Context(), "POST", "http://chat.example.test/gateway"+c.path, strings.NewReader(c.body))
	req.Header.Set("Anthropic-Version", "2023-06-01")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != status || calls.Load() != 1 {
		t.Fatalf("%s status=%d calls=%d body=%.150s", c.operation, rec.Code, calls.Load(), rec.Body.String())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := s.WaitObservers(ctx); err != nil {
		t.Fatal(err)
	}
	var usage meta.Usage
	var terminal string
	for (status == 200 && usage.Availability == "") || terminal == "" {
		select {
		case event := <-obs.events:
			switch event.Type {
			case "usage":
				usage, _ = event.Payload["usage"].(meta.Usage)
			case "request.completed", "request.failed":
				terminal = event.Type
			}
		case <-ctx.Done():
			t.Fatalf("terminal=%s usage=%+v", terminal, usage)
		}
	}
	if (status == 200) != (terminal == "request.completed") {
		t.Fatalf("terminal=%s", terminal)
	}
	return usage
}

func TestNativeEmbeddings(t *testing.T) {
	c := nativeCase{"openai.embeddings", "/v1/embeddings", `{"model":"model-a","input":"hi"}`}
	c.cancel(t)
	c.run(t, "data: {}\n\n", true, 502)
	for _, bad := range []string{"-1", "1.5", "9223372036854775808"} {
		c.run(t, `{"data":[{"index":0,"embedding":[1]}],"usage":{"prompt_tokens":0,"total_tokens":`+bad+`}}`, false, 502)
	}
	partial := c.run(t, `{"data":[{"index":0,"embedding":[1]}],"usage":{"prompt_tokens":0}}`, false, 200)
	if partial.Availability != meta.UsagePartial || partial.InputTokens == nil || *partial.InputTokens != 0 || partial.TotalTokens != nil {
		t.Fatal(partial)
	}
	u := c.run(t, `{"data":[{"index":0,"embedding":[1]}],"usage":{"prompt_tokens":0,"total_tokens":0}}`, false, 200)
	if u.Availability != meta.UsageReported || u.InputTokens == nil || *u.InputTokens != 0 || u.OutputTokens != nil {
		t.Fatal(u)
	}
	c.run(t, `{"data":[{"index":1,"index":0,"embedding":[1]}]}`, false, 502)
}

func (c nativeCase) cancel(t *testing.T) {
	t.Helper()
	started, stopped := make(chan struct{}, 2), make(chan struct{}, 2)
	up := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		select {
		case <-r.Context().Done():
			stopped <- struct{}{}
		case <-time.After(4 * time.Second):
		}
	}))
	defer up.Close()
	s := readinessServer(t, readinessOptions{operation: c.operation, upstream: up.URL, caps: map[string]string{"streaming": "true"}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "POST", "http://chat.example.test/gateway"+c.path, strings.NewReader(c.body))
	req.Header.Set("Anthropic-Version", "2023-06-01")
	done := make(chan struct{})
	go func() { defer close(done); s.Handler().ServeHTTP(httptest.NewRecorder(), req) }()
	select {
	case <-started:
		cancel()
	case <-time.After(2 * time.Second):
		t.Fatal("no upstream request")
	}
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream not canceled")
	}
	<-done
	if len(started) != 0 {
		t.Fatal("canceled request replayed")
	}
}
