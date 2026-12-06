package drain

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// ListenerBarrier is the per-listener view of the shared instance barrier.
// New listeners inherit the controller barrier so they never bypass drain.
type ListenerBarrier struct {
	controller *Controller
	name       string
}

// Name returns the listener identity.
func (l *ListenerBarrier) Name() string {
	if l == nil {
		return ""
	}
	return l.name
}

// Active reports whether this listener must reject new requests.
func (l *ListenerBarrier) Active() bool {
	return l != nil && l.controller != nil && l.controller.BarrierActive()
}

// Middleware rejects new HTTP requests (including new streams on existing
// HTTP/1.1 keep-alive and HTTP/2 connections) once the barrier is active.
// Requests already admitted before the barrier stay with the handler.
func (l *ListenerBarrier) Middleware(next http.Handler) http.Handler {
	if next == nil {
		next = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l == nil || l.controller == nil {
			next.ServeHTTP(w, r)
			return
		}
		admission, err := l.controller.BeginAdmission()
		if err != nil {
			writeBarrierRejected(w)
			return
		}
		defer admission.Finish()
		admission.Promote(ClassRunning)
		tracked := &responseTracker{ResponseWriter: w, admission: &admission}
		next.ServeHTTP(tracked, r)
		if tracked.wrote {
			admission.Promote(ClassResponse)
		}
		admission.Promote(ClassCleanup)
	})
}

type responseTracker struct {
	http.ResponseWriter
	admission *Admission
	wrote     bool
}

func (r *responseTracker) WriteHeader(statusCode int) {
	r.wrote = true
	r.ResponseWriter.WriteHeader(statusCode)
}

func (r *responseTracker) Write(p []byte) (int, error) {
	r.wrote = true
	return r.ResponseWriter.Write(p)
}

func (r *responseTracker) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func writeBarrierRejected(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":  "draining",
		"reason": "admission_barrier",
	})
}

// MayReplayForUpgrade reports whether a request may be reassigned during
// handoff. Sent or unknown upstream send states must never be replayed for
// upgrade; only proven-not-sent requests may move.
func MayReplayForUpgrade(evidence attempt.Evidence) bool {
	return evidence.State == plugin.SendStateNotSent && evidence.AllStepsNotSent
}

// ErrUnknownSend blocks upgrade replay when send state is uncertain.
var ErrUnknownSend = errors.New("drain: unknown send state cannot be replayed")

// ErrAlreadySent blocks upgrade replay after a send was observed.
var ErrAlreadySent = errors.New("drain: sent request cannot be replayed for upgrade")

// DecideReassign applies the upgrade handoff rule for one request.
func DecideReassign(evidence attempt.Evidence) error {
	switch {
	case evidence.State == plugin.SendStateNotSent && evidence.AllStepsNotSent:
		return nil
	case evidence.State == plugin.SendStateSent:
		return ErrAlreadySent
	default:
		return ErrUnknownSend
	}
}

// IngressSimulator models an external L7 allocator with an explicit barrier
// covering keep-alive and HTTP/2 new streams. InferBraid does not replace the
// real ingress; this type is the documented deploy/test hook.
type IngressSimulator struct {
	mu       sync.Mutex
	barrier  bool
	backends []string
	primary  string
	draining string
	sent     map[string]string
	unknown  map[string]struct{}
	failures int
	replays  int
	cutoffs  int
}

// NewIngressSimulator constructs an L7 allocator over the given backends.
func NewIngressSimulator(backends ...string) *IngressSimulator {
	sim := &IngressSimulator{
		backends: append([]string(nil), backends...),
		sent:     make(map[string]string),
		unknown:  make(map[string]struct{}),
	}
	if len(backends) > 0 {
		sim.primary = backends[0]
	}
	return sim
}

// RaiseBarrier stops allocating new requests to draining and switches primary.
func (s *IngressSimulator) RaiseBarrier(draining, replacement string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.barrier = true
	s.draining = draining
	if replacement != "" {
		s.primary = replacement
	}
}

// BarrierRaised reports whether the L7 barrier is active.
func (s *IngressSimulator) BarrierRaised() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.barrier
}

// Allocate selects a backend for a new request. With the barrier raised,
// draining never receives new traffic. Unknown/sent requests are not replayed.
func (s *IngressSimulator) Allocate(requestID string, evidence attempt.Evidence) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if requestID == "" {
		return "", errors.New("drain: empty request id")
	}
	if _, unknown := s.unknown[requestID]; unknown {
		s.failures++
		return "", ErrUnknownSend
	}
	if backend, ok := s.sent[requestID]; ok {
		// Already sent: stick to original backend; never replay.
		s.replays++
		return backend, ErrAlreadySent
	}
	if err := DecideReassign(evidence); err != nil && evidence.State != plugin.SendStateNotSent {
		if errors.Is(err, ErrUnknownSend) {
			s.unknown[requestID] = struct{}{}
			s.failures++
		}
		return "", err
	}
	backend := s.primary
	if s.barrier && backend == s.draining {
		for _, candidate := range s.backends {
			if candidate != s.draining {
				backend = candidate
				break
			}
		}
		if backend == s.draining {
			s.failures++
			return "", ErrBarrier
		}
	}
	s.sent[requestID] = backend
	return backend, nil
}

// MarkSent records that a request was observed as sent to a backend.
func (s *IngressSimulator) MarkSent(requestID, backend string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent[requestID] = backend
}

// MarkUnknown records uncertain send state so upgrade must not replay.
func (s *IngressSimulator) MarkUnknown(requestID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unknown[requestID] = struct{}{}
}

// RecordCutoff counts truncated streams attributed to a bad upgrade.
func (s *IngressSimulator) RecordCutoff() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cutoffs++
}

// Stats returns allocator counters used by upgrade acceptance.
func (s *IngressSimulator) Stats() (failures, replays, cutoffs int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failures, s.replays, s.cutoffs
}
