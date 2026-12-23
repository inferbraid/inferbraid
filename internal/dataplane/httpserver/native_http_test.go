package httpserver_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func (c nativeCase) httpErrors(t *testing.T) {
	t.Helper()
	for status, kind := range map[int]string{429: "business_rejected", 503: "upstream_http_error"} {
		var calls atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "busy")
		}))
		obs := &recordingObserver{events: make(chan plugin.Event, 16)}
		s := readinessServer(t, readinessOptions{operation: c.operation, upstream: up.URL, observer: obs})
		req := httptest.NewRequestWithContext(t.Context(), "POST", "http://chat.example.test/gateway"+c.path, strings.NewReader(c.body))
		req.Header.Set("Anthropic-Version", "2023-06-01")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		up.Close()
		if rec.Code != status || rec.Body.String() != "busy" || calls.Load() != 1 {
			t.Fatalf("status=%d calls=%d body=%s", rec.Code, calls.Load(), rec.Body.String())
		}
		deadline := time.After(3 * time.Second)
		for {
			select {
			case e := <-obs.events:
				if e.Type == "request.completed" {
					t.Fatal("HTTP failure recorded as success")
				}
				if e.Type != "request.failed" {
					continue
				}
				if e.Payload["failureKind"] != kind {
					t.Fatalf("unexpected failure: %v", e.Payload)
				}
			case <-deadline:
				t.Fatal("missing failure event")
			}
			break
		}
	}
}

func TestEmbeddingHTTPFailures(t *testing.T) {
	nativeCase{"openai.embeddings", "/v1/embeddings", `{"model":"model-a","input":"hi"}`}.httpErrors(t)
}
