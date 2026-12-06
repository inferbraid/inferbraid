package httpserver

import "net/http"

// eventWriter records the downstream status for observer events. It does not
// write an access line and preserves streaming interfaces used by the proxy.
type eventWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *eventWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *eventWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	return w.ResponseWriter.Write(p)
}

func (w *eventWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *eventWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
