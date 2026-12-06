package proxy

import (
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
	started bool
	stream  bool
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
	if !w.stream {
		return w.ResponseWriter.Write(p)
	}
	controller := http.NewResponseController(w.ResponseWriter)
	_ = controller.SetWriteDeadline(time.Now().Add(w.timeout))
	// Arm the deadline only while writing or flushing; waiting upstream is
	// bounded separately by the stream's first-content and idle deadlines.
	defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		return n, err
	}
	return n, controller.Flush()
}
