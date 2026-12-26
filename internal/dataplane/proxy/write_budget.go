package proxy

import (
	"context"
	"net/http"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
)

// WithWriteBudget bounds downstream writes without a fixed lifetime for SSE.
// The HTTP server should retain its read deadlines and leave WriteTimeout unset.
func WithWriteBudget(handler http.Handler, timeout time.Duration) http.Handler {
	if timeout <= 0 {
		return handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(&budgetWriter{ResponseWriter: w, timeout: timeout}, r)
	})
}

type budgetWriter struct {
	http.ResponseWriter
	timeout time.Duration
	attempt context.Context
	started bool
	stream  bool
}

// BindAttemptWrites interrupts a blocked downstream write when the active
// attempt loses authorization. Binding and unbinding run on the handler.
func BindAttemptWrites(w http.ResponseWriter, ctx context.Context) func() {
	for {
		if b, ok := w.(*budgetWriter); ok {
			b.attempt = ctx
			return func() { b.attempt = nil }
		}
		next, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return func() {}
		}
		w = next.Unwrap()
	}
}

func (w *budgetWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *budgetWriter) WriteHeader(status int) {
	if !w.started && status >= 200 {
		w.started = true
		w.stream = transport.IsEventStream(w.Header())
		if !w.stream {
			_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(w.timeout))
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *budgetWriter) Write(p []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	controller := http.NewResponseController(w.ResponseWriter)
	if w.stream {
		_ = controller.SetWriteDeadline(time.Now().Add(w.timeout))
	}
	if ctx := w.attempt; ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		done := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(done)
			_ = controller.SetWriteDeadline(time.Now())
		})
		defer func() {
			if !stop() {
				<-done
			}
		}()
	}
	if !w.stream {
		return w.ResponseWriter.Write(p)
	}
	// Arm the deadline only while writing or flushing; waiting upstream is
	// bounded separately by the stream's first-content and idle deadlines.
	defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		return n, err
	}
	return n, controller.Flush()
}
