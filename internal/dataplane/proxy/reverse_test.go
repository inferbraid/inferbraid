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

func TestForwardAttemptFlushesFirstSSEFrameBeforeUpstreamEnds(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-release
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(func() {
		close(release)
		upstream.Close()
	})

	client := transport.NewHTTPClientWithOptions(transport.Options{AllowLoopback: true})
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, upstream.URL, strings.NewReader(`{}`))
	writer := newFlushWriter()
	done := make(chan error, 1)
	go func() {
		_, err := proxy.ForwardAttempt(context.Background(), client, writer, request, proxy.AttemptOptions{
			TargetURL: upstream.URL, TargetID: "endpoint", TargetGeneration: "one",
			Revalidate:          func(_, _ string) bool { return true },
			FirstContentTimeout: time.Second, StreamIdleTimeout: time.Second,
		})
		done <- err
	}()

	select {
	case frame := <-writer.writes:
		if !strings.Contains(frame, "data: first") {
			t.Fatalf("frame = %q", frame)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first frame was not flushed")
	}
	select {
	case err := <-done:
		t.Fatalf("proxy ended before upstream release: %v", err)
	default:
	}
}

func TestForwardAttemptCancelsUpstream(t *testing.T) {
	t.Parallel()
	canceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-canceled
	}))
	t.Cleanup(upstream.Close)

	client := transport.NewHTTPClientWithOptions(transport.Options{AllowLoopback: true})
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, upstream.URL, strings.NewReader(`{}`))
	done := make(chan error, 1)
	go func() {
		_, err := proxy.ForwardAttempt(ctx, client, httptest.NewRecorder(), request, proxy.AttemptOptions{
			TargetURL: upstream.URL, TargetID: "endpoint", TargetGeneration: "one",
			Revalidate: func(_, _ string) bool { return true },
		})
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("proxy did not stop after cancellation")
	}
	close(canceled)
}

func TestForwardAttemptHeartbeatDoesNotSatisfyFirstContentTimeout(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, ": heartbeat\n\n")
		w.(http.Flusher).Flush()
		time.Sleep(100 * time.Millisecond)
		_, _ = io.WriteString(w, "data: late\n\n")
	}))
	t.Cleanup(upstream.Close)

	client := transport.NewHTTPClientWithOptions(transport.Options{AllowLoopback: true})
	request := httptest.NewRequestWithContext(context.Background(), http.MethodPost, upstream.URL, strings.NewReader(`{}`))
	writer := newFlushWriter()
	result, err := proxy.ForwardAttempt(context.Background(), client, writer, request, proxy.AttemptOptions{
		TargetURL: upstream.URL, TargetID: "endpoint", TargetGeneration: "one",
		Revalidate:          func(_, _ string) bool { return true },
		FirstContentTimeout: 20 * time.Millisecond,
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if result.Committed {
		t.Fatal("heartbeat committed the downstream response")
	}
	select {
	case frame := <-writer.writes:
		t.Fatalf("unexpected downstream frame %q", frame)
	default:
	}
}

type flushWriter struct {
	header http.Header
	writes chan string
}

func newFlushWriter() *flushWriter {
	return &flushWriter{header: make(http.Header), writes: make(chan string, 8)}
}

func (w *flushWriter) Header() http.Header { return w.header }
func (w *flushWriter) WriteHeader(int)     {}
func (w *flushWriter) Write(p []byte) (int, error) {
	w.writes <- string(p)
	return len(p), nil
}
func (w *flushWriter) Flush() {}
