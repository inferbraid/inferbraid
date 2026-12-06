// Package mockopenai provides an OpenAI-compatible chat mock for local/e2e tests.
package mockopenai

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/inferbraid/inferbraid/internal/testutil"
)

// RedactedValue replaces captured credential values.
const RedactedValue = testutil.RedactedValue

var instanceSequence atomic.Uint64

// Usage is the upstream-reported token usage returned by the mock.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// StreamFrame is one OpenAI-compatible SSE content frame.
type StreamFrame struct {
	Content string
	Raw     string
	Usage   *Usage
}

// BusinessError configures an OpenAI-compatible non-2xx response.
type BusinessError struct {
	Status  int
	Code    string
	Type    string
	Message string
}

// Barrier reports when a handler reaches a point and blocks until released.
type Barrier struct {
	reached     chan struct{}
	release     chan struct{}
	reachedOnce sync.Once
	releaseOnce sync.Once
}

// NewBarrier creates a closed controllable gate.
func NewBarrier() *Barrier {
	return &Barrier{reached: make(chan struct{}), release: make(chan struct{})}
}

// Reached closes when a request first reaches the barrier.
func (b *Barrier) Reached() <-chan struct{} { return b.reached }

// Release opens the barrier permanently.
func (b *Barrier) Release() { b.releaseOnce.Do(func() { close(b.release) }) }

func (b *Barrier) wait(ctx context.Context) error {
	b.reachedOnce.Do(func() { close(b.reached) })
	select {
	case <-b.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type config struct {
	instanceID           string
	revision             string
	usage                Usage
	frames               []StreamFrame
	firstFrameBarrier    *Barrier
	finalFrameBarrier    *Barrier
	businessError        *BusinessError
	interruptAfterFrames int
	clock                testutil.Clock
}

// Option configures a mock server.
type Option func(*config)

// WithInstanceID assigns a stable instance ID for diagnostics.
func WithInstanceID(instanceID string) Option {
	return func(config *config) { config.instanceID = instanceID }
}

// WithRevision records the configuration revision in snapshots.
func WithRevision(revision string) Option {
	return func(config *config) { config.revision = revision }
}

// WithUsage configures usage in JSON and the final SSE data frame.
func WithUsage(usage Usage) Option {
	return func(config *config) { config.usage = usage }
}

// WithStreamFrames configures the content frames written before [DONE].
func WithStreamFrames(frames ...StreamFrame) Option {
	return func(config *config) { config.frames = append([]StreamFrame(nil), frames...) }
}

// WithFirstFrameBarrier blocks immediately before the first SSE frame.
func WithFirstFrameBarrier(barrier *Barrier) Option {
	return func(config *config) { config.firstFrameBarrier = barrier }
}

// WithFinalFrameBarrier blocks after content frames and before the final frame.
func WithFinalFrameBarrier(barrier *Barrier) Option {
	return func(config *config) { config.finalFrameBarrier = barrier }
}

// WithBusinessError configures all valid chat requests to return an error.
func WithBusinessError(businessError BusinessError) Option {
	return func(config *config) { config.businessError = &businessError }
}

// WithInterruptAfterFrames closes the connection after count SSE frames.
func WithInterruptAfterFrames(count int) Option {
	return func(config *config) { config.interruptAfterFrames = count }
}

// WithClock supplies the time source used in JSON responses and observations.
func WithClock(clock testutil.Clock) Option {
	return func(config *config) { config.clock = clock }
}

// CapturedRequest is the redacted request state retained by the mock.
type CapturedRequest struct {
	RequestID string      `json:"requestId"`
	Model     string      `json:"model"`
	Stream    bool        `json:"stream"`
	Header    http.Header `json:"header"`
	Cancelled bool        `json:"cancelled"`
}

// StreamWrite reports an active SSE write.
type StreamWrite struct {
	RequestID string
	Frame     int
	Final     bool
}

// Server is an independently identifiable and observable OpenAI chat mock.
type Server struct {
	Mux          *http.ServeMux
	ChatRequests atomic.Int64

	id                string
	config            config
	recorder          *testutil.Recorder
	requestSequence   atomic.Uint64
	activeStreams     atomic.Int64
	requestsMu        sync.Mutex
	requests          []CapturedRequest
	cancellations     chan CapturedRequest
	streamWrites      chan StreamWrite
	firstFrameWritten chan struct{}
	firstFrameOnce    sync.Once
	finalFrameWritten chan struct{}
	finalFrameOnce    sync.Once
}

// New returns an HTTP mux implementing healthz + chat completions.
func New(options ...Option) *Server {
	cfg := config{
		usage: Usage{PromptTokens: 8, CompletionTokens: 16, TotalTokens: 24},
		clock: realClock{},
	}
	for _, option := range options {
		option(&cfg)
	}
	if cfg.instanceID == "" {
		cfg.instanceID = newInstanceID()
	}
	s := &Server{
		Mux:               http.NewServeMux(),
		id:                cfg.instanceID,
		config:            cfg,
		recorder:          testutil.NewRecorder(cfg.instanceID),
		cancellations:     make(chan CapturedRequest, 1024),
		streamWrites:      make(chan StreamWrite, 1024),
		firstFrameWritten: make(chan struct{}),
		finalFrameWritten: make(chan struct{}),
	}
	s.recorder.SetRevision(cfg.revision)
	s.Mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "instanceId": s.id})
	})
	s.Mux.HandleFunc("POST /v1/chat/completions", s.handleChat)
	s.Mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{
			"error":  "not_found",
			"path":   r.URL.Path,
			"method": r.Method,
		})
	})
	return s
}

// Handler returns the mock HTTP handler.
func (s *Server) Handler() http.Handler { return s.Mux }

// InstanceID returns this mock's independent identity.
func (s *Server) InstanceID() string { return s.id }

// FirstFrameWritten closes after the first SSE content frame is flushed.
func (s *Server) FirstFrameWritten() <-chan struct{} { return s.firstFrameWritten }

// FinalFrameWritten closes after [DONE] is flushed.
func (s *Server) FinalFrameWritten() <-chan struct{} { return s.finalFrameWritten }

// Cancellations receives redacted snapshots of cancelled requests.
func (s *Server) Cancellations() <-chan CapturedRequest { return s.cancellations }

// StreamWrites receives frame-write observations while streams are active.
func (s *Server) StreamWrites() <-chan StreamWrite { return s.streamWrites }

// Requests returns independent copies of all captured requests.
func (s *Server) Requests() []CapturedRequest {
	s.requestsMu.Lock()
	defer s.requestsMu.Unlock()
	out := make([]CapturedRequest, len(s.requests))
	for i, request := range s.requests {
		out[i] = request
		out[i].Header = request.Header.Clone()
	}
	return out
}

// SetRevision updates the revision retained in future diagnostic snapshots.
func (s *Server) SetRevision(revision string) { s.recorder.SetRevision(revision) }

// Snapshot returns shared-format diagnostics for later integration suites.
func (s *Server) Snapshot() testutil.Snapshot {
	s.recorder.SetCounter("chat_requests", s.ChatRequests.Load())
	s.recorder.SetCounter("active_streams", s.activeStreams.Load())
	return s.recorder.Snapshot()
}

type chatReq struct {
	Model    string `json:"model"`
	Stream   bool   `json:"stream"`
	Messages []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	s.ChatRequests.Add(1)
	s.recorder.AddCounter("chat_requests", 1)
	requestID := fmt.Sprintf("%s-%d", s.id, s.requestSequence.Add(1))
	captured := CapturedRequest{RequestID: requestID, Header: redactHeader(r.Header)}
	s.recorder.Record(testutil.Event{
		Time:      s.config.clock.Now(),
		Direction: "receive",
		Kind:      "chat_request",
		RequestID: requestID,
	})
	defer func() {
		captured.Cancelled = r.Context().Err() != nil
		s.requestsMu.Lock()
		s.requests = append(s.requests, captured)
		s.requestsMu.Unlock()
		if captured.Cancelled {
			s.recorder.AddCounter("cancellations", 1)
			s.recorder.Record(testutil.Event{
				Time:      s.config.clock.Now(),
				Direction: "receive",
				Kind:      "cancel",
				RequestID: requestID,
			})
			select {
			case s.cancellations <- captured:
			default:
				s.recorder.AddCounter("dropped_signals", 1)
			}
		}
	}()

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_body", "invalid_request_error", "request body could not be read")
		return
	}
	var req chatReq
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "invalid json")
		return
	}
	captured.Model = req.Model
	captured.Stream = req.Stream
	if req.Model == "" {
		writeError(w, http.StatusBadRequest, "model_required", "invalid_request_error", "model required")
		return
	}
	if businessError := s.config.businessError; businessError != nil {
		status := businessError.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		writeError(w, status, businessError.Code, businessError.Type, businessError.Message)
		return
	}
	last := ""
	if n := len(req.Messages); n > 0 {
		last = req.Messages[n-1].Content
	}
	content := fmt.Sprintf("mock reply from %s: %s", req.Model, last)
	if req.Stream {
		s.handleStream(w, r, requestID, req.Model, content)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      requestID,
		"object":  "chat.completion",
		"created": s.config.clock.Now().Unix(),
		"model":   req.Model,
		"choices": []map[string]any{
			{
				"index": 0,
				"message": map[string]string{
					"role":    "assistant",
					"content": content,
				},
				"finish_reason": "stop",
			},
		},
		"usage": s.config.usage,
	})
	s.recorder.Record(testutil.Event{
		Time:      s.config.clock.Now(),
		Direction: "send",
		Kind:      "chat_response",
		RequestID: requestID,
	})
}

func (s *Server) handleStream(
	w http.ResponseWriter,
	r *http.Request,
	requestID string,
	model string,
	defaultContent string,
) {
	s.activeStreams.Add(1)
	s.recorder.SetCounter("active_streams", s.activeStreams.Load())
	defer func() {
		s.activeStreams.Add(-1)
		s.recorder.SetCounter("active_streams", s.activeStreams.Load())
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	frames := s.config.frames
	if frames == nil {
		frames = []StreamFrame{{Content: defaultContent}}
	}
	for index, frame := range frames {
		if index == 0 && s.config.firstFrameBarrier != nil {
			if err := s.config.firstFrameBarrier.wait(r.Context()); err != nil {
				return
			}
		}
		if err := writeStreamFrame(w, requestID, model, frame); err != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
		s.signalStreamWrite(StreamWrite{RequestID: requestID, Frame: index + 1})
		if index == 0 {
			s.firstFrameOnce.Do(func() { close(s.firstFrameWritten) })
		}
		s.recorder.Record(testutil.Event{
			Time:      s.config.clock.Now(),
			Direction: "send",
			Kind:      "stream_frame",
			RequestID: requestID,
			Metadata:  map[string]string{"frame": fmt.Sprintf("%d", index+1)},
		})
		if s.config.interruptAfterFrames > 0 && index+1 >= s.config.interruptAfterFrames {
			s.recorder.AddCounter("interruptions", 1)
			interruptConnection(w)
			return
		}
	}
	if s.config.finalFrameBarrier != nil {
		if err := s.config.finalFrameBarrier.wait(r.Context()); err != nil {
			return
		}
	}
	usageFrame := StreamFrame{Usage: &s.config.usage}
	if err := writeStreamFrame(w, requestID, model, usageFrame); err != nil {
		return
	}
	if _, err := io.WriteString(w, "data: [DONE]\n\n"); err != nil {
		return
	}
	if flusher != nil {
		flusher.Flush()
	}
	s.signalStreamWrite(StreamWrite{RequestID: requestID, Frame: len(frames) + 1, Final: true})
	s.finalFrameOnce.Do(func() { close(s.finalFrameWritten) })
	s.recorder.Record(testutil.Event{
		Time:      s.config.clock.Now(),
		Direction: "send",
		Kind:      "stream_final",
		RequestID: requestID,
	})
}

func (s *Server) signalStreamWrite(write StreamWrite) {
	select {
	case s.streamWrites <- write:
	default:
		s.recorder.AddCounter("dropped_signals", 1)
	}
}

func writeStreamFrame(w io.Writer, requestID, model string, frame StreamFrame) error {
	if frame.Raw != "" {
		_, err := fmt.Fprintf(w, "data: %s\n\n", frame.Raw)
		return err
	}
	payload := map[string]any{
		"id":     requestID,
		"object": "chat.completion.chunk",
		"model":  model,
		"choices": []map[string]any{{
			"index": 0,
			"delta": map[string]string{"content": frame.Content},
		}},
	}
	if frame.Usage != nil {
		payload["choices"] = []any{}
		payload["usage"] = frame.Usage
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", encoded)
	return err
}

func interruptConnection(w http.ResponseWriter) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return
	}
	connection, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	_ = buffered.Flush()
	_ = connection.Close()
}

func redactHeader(header http.Header) http.Header {
	out := make(http.Header, len(header))
	for key, values := range header {
		if sensitiveHeader(key) {
			out[key] = []string{RedactedValue}
			continue
		}
		out[key] = append([]string(nil), values...)
	}
	return out
}

func sensitiveHeader(key string) bool {
	normalized := strings.ToLower(key)
	for _, fragment := range []string{"auth", "api-key", "credential", "cookie", "password", "secret", "token"} {
		if strings.Contains(normalized, fragment) {
			return true
		}
	}
	return false
}

func writeError(w http.ResponseWriter, status int, code, errorType, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"type":    errorType,
			"message": message,
		},
	})
}

func newInstanceID() string {
	var random [6]byte
	if _, err := rand.Read(random[:]); err == nil {
		return "mock-" + hex.EncodeToString(random[:])
	}
	return fmt.Sprintf("mock-%d", instanceSequence.Add(1))
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) After(duration time.Duration) <-chan time.Time { return time.After(duration) }

func (realClock) NewTimer(duration time.Duration) testutil.Timer {
	return &realTimer{timer: time.NewTimer(duration)}
}

type realTimer struct {
	timer *time.Timer
}

func (timer *realTimer) C() <-chan time.Time               { return timer.timer.C }
func (timer *realTimer) Stop() bool                        { return timer.timer.Stop() }
func (timer *realTimer) Reset(duration time.Duration) bool { return timer.timer.Reset(duration) }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
