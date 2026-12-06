package proxy_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/proxy"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
)

func TestForwardAttemptStreamIdleRequiresContent(t *testing.T) {
	t.Parallel()
	canceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(canceled)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-ticker.C:
				_, _ = io.WriteString(w, ": heartbeat\n\n")
				w.(http.Flusher).Flush()
			}
		}
	}))
	t.Cleanup(upstream.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, upstream.URL, strings.NewReader(`{}`))
	writer := httptest.NewRecorder()
	result, err := proxy.ForwardAttempt(ctx, transport.NewHTTPClientWithOptions(transport.Options{AllowLoopback: true}),
		writer, request, proxy.AttemptOptions{
			TargetURL: upstream.URL, TargetID: "endpoint", TargetGeneration: "one",
			Revalidate:          func(_, _ string) bool { return true },
			FirstContentTimeout: time.Second, StreamIdleTimeout: 75 * time.Millisecond,
		})
	if !result.Committed || !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("committed = %t, err = %v, caller context = %v", result.Committed, err, ctx.Err())
	}
	if !strings.HasPrefix(writer.Body.String(), "data: first\n\n") {
		t.Fatalf("missing first content: %q", writer.Body)
	}
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("idle timeout did not cancel the upstream")
	}
}

func TestForwardAttemptBoundsUnterminatedSSEFrame(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: "+strings.Repeat("x", 64<<10))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, upstream.URL, strings.NewReader(`{}`))
	result, err := proxy.ForwardAttempt(ctx, transport.NewHTTPClientWithOptions(transport.Options{AllowLoopback: true}),
		httptest.NewRecorder(), request, proxy.AttemptOptions{
			TargetURL: upstream.URL, TargetID: "endpoint", TargetGeneration: "one",
			Revalidate: func(_, _ string) bool { return true }, MaxFrameBytes: 16 << 10,
			FirstContentTimeout: time.Second,
		})
	if result.Committed || err == nil || !strings.Contains(err.Error(), "SSE frame exceeded limit") {
		t.Fatalf("committed = %t, err = %v", result.Committed, err)
	}
}
