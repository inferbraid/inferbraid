// Package testutil provides deterministic local fixtures shared by integration
// and end-to-end tests.
package testutil

import (
	"maps"
	"strings"
	"sync"
	"time"
)

// RedactedValue replaces secret-bearing values retained by test fixtures.
const RedactedValue = "[REDACTED]"

// Event is one ordered send, receive, state, or fault observation.
type Event struct {
	Sequence  uint64            `json:"sequence"`
	Time      time.Time         `json:"time,omitzero"`
	Direction string            `json:"direction,omitempty"`
	Kind      string            `json:"kind"`
	RequestID string            `json:"requestId,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

// Snapshot is the shared failure-diagnostic format used by local fixtures.
type Snapshot struct {
	InstanceID string           `json:"instanceId"`
	Revision   string           `json:"revision,omitempty"`
	Counters   map[string]int64 `json:"counters"`
	Events     []Event          `json:"events"`
}

// Recorder stores bounded, redacted diagnostic state in event order.
type Recorder struct {
	mu         sync.Mutex
	instanceID string
	revision   string
	counters   map[string]int64
	events     []Event
	maxEvents  int
	nextSeq    uint64
}

// NewRecorder creates a recorder retaining at most 1024 recent events.
func NewRecorder(instanceID string) *Recorder {
	return &Recorder{
		instanceID: instanceID,
		counters:   make(map[string]int64),
		maxEvents:  1024,
	}
}

// SetRevision records the configuration revision relevant to later failures.
func (r *Recorder) SetRevision(revision string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.revision = revision
}

// AddCounter changes a named counter by delta.
func (r *Recorder) AddCounter(name string, delta int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counters[name] += delta
}

// SetCounter sets a named counter.
func (r *Recorder) SetCounter(name string, value int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counters[name] = value
}

// Record appends an event after redacting sensitive metadata.
func (r *Recorder) Record(event Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextSeq++
	event.Sequence = r.nextSeq
	event.Metadata = RedactMetadata(event.Metadata)
	r.events = append(r.events, event)
	if len(r.events) > r.maxEvents {
		drop := len(r.events) - r.maxEvents
		r.events = append([]Event(nil), r.events[drop:]...)
	}
}

// Snapshot returns an immutable copy of the current diagnostics.
func (r *Recorder) Snapshot() Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	counters := make(map[string]int64, len(r.counters))
	maps.Copy(counters, r.counters)
	events := make([]Event, len(r.events))
	for i, event := range r.events {
		events[i] = event
		events[i].Metadata = cloneStrings(event.Metadata)
	}
	return Snapshot{
		InstanceID: r.instanceID,
		Revision:   r.revision,
		Counters:   counters,
		Events:     events,
	}
}

// RedactMetadata copies metadata and removes credential plaintext.
func RedactMetadata(metadata map[string]string) map[string]string {
	if metadata == nil {
		return nil
	}
	out := make(map[string]string, len(metadata))
	for key, value := range metadata {
		if isSensitiveKey(key) {
			out[key] = RedactedValue
			continue
		}
		out[key] = value
	}
	return out
}

func isSensitiveKey(key string) bool {
	normalized := strings.ToLower(strings.ReplaceAll(key, "_", "-"))
	for _, fragment := range []string{"auth", "api-key", "credential", "cookie", "password", "secret", "token"} {
		if strings.Contains(normalized, fragment) {
			return true
		}
	}
	return false
}

func cloneStrings(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	out := make(map[string]string, len(values))
	maps.Copy(out, values)
	return out
}
