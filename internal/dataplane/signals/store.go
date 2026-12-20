// Package signals maintains host-facing scheduling signal views with
// sample-time freshness. Arrival time never extends or refreshes a sample.
package signals

import (
	"sync"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Clock is the time source used for freshness checks. Tests may inject a
// virtual clock; production uses wall time.
type Clock interface {
	Now() time.Time
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

// Key uniquely identifies one stored scheduling signal.
type Key struct {
	EndpointID string
	Generation string
	Name       string
	Source     string
}

// Record is one stored sample plus optional diagnostic arrival time.
type Record struct {
	Signal    plugin.Signal
	ArrivedAt time.Time // diagnostic only; never used for freshness
}

// Store holds the latest sample per Key. Freshness is determined solely by
// Signal.SampledAt / Signal.ExpiresAt relative to Clock.Now().
type Store struct {
	mu           sync.RWMutex
	clock        Clock
	byKey        map[Key]Record
	arrived      int64
	rejectedLate int64
}

// NewStore constructs an empty signal store.
func NewStore(clock Clock) *Store {
	if clock == nil {
		clock = wallClock{}
	}
	return &Store{
		clock: clock,
		byKey: make(map[Key]Record),
	}
}

// Upsert stores samples. Late samples (already expired at ingest) are retained
// for diagnostics when keepLate is true, but Fresh/View never treat them as
// current. Arrival time is recorded separately and does not rewrite SampledAt
// or ExpiresAt.
func (s *Store) Upsert(signals []plugin.Signal, keepLate bool) {
	if len(signals) == 0 {
		return
	}
	now := s.clock.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sig := range signals {
		if sig.EndpointID == "" || sig.Name == "" {
			continue
		}
		key := Key{
			EndpointID: sig.EndpointID,
			Generation: sig.Generation,
			Name:       sig.Name,
			Source:     sig.Source,
		}
		late := !sig.ExpiresAt.IsZero() && !sig.ExpiresAt.After(now)
		if late {
			s.rejectedLate++
			if !keepLate {
				continue
			}
		}
		s.byKey[key] = Record{Signal: sig, ArrivedAt: now}
		s.arrived++
	}
}

// Fresh returns the signal for key if it is still valid at Clock.Now().
// Generation must match exactly. Arrival time is ignored.
func (s *Store) Fresh(endpointID, generation, name, source string) (plugin.Signal, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.byKey[Key{
		EndpointID: endpointID,
		Generation: generation,
		Name:       name,
		Source:     source,
	}]
	if !ok {
		return plugin.Signal{}, false
	}
	if !isFresh(rec.Signal, s.clock.Now()) {
		return plugin.Signal{}, false
	}
	return rec.Signal, true
}

// View returns all currently fresh signals for an endpoint generation.
// sourceFilter empty means any source.
func (s *Store) View(endpointID, generation, sourceFilter string) []plugin.Signal {
	now := s.clock.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]plugin.Signal, 0)
	for key, rec := range s.byKey {
		if key.EndpointID != endpointID || key.Generation != generation {
			continue
		}
		if sourceFilter != "" && key.Source != sourceFilter {
			continue
		}
		if !isFresh(rec.Signal, now) {
			continue
		}
		out = append(out, rec.Signal)
	}
	return out
}

// LookupAnySource returns a fresh signal matching endpoint/generation/name
// from any source. Prefer the newest SampledAt when multiple exist.
func (s *Store) LookupAnySource(endpointID, generation, name string) (plugin.Signal, bool) {
	now := s.clock.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	var best plugin.Signal
	found := false
	for key, rec := range s.byKey {
		if key.EndpointID != endpointID || key.Generation != generation || key.Name != name {
			continue
		}
		if !isFresh(rec.Signal, now) {
			continue
		}
		if !found || rec.Signal.SampledAt.After(best.SampledAt) {
			best = rec.Signal
			found = true
		}
	}
	return best, found
}

// Stats returns ingest counters for diagnostics.
func (s *Store) Stats() (arrived, rejectedLate int64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.arrived, s.rejectedLate
}

func isFresh(sig plugin.Signal, now time.Time) bool {
	if sig.ExpiresAt.IsZero() {
		return false
	}
	// ExpiresAt is exclusive upper bound: equal means stale.
	return sig.ExpiresAt.After(now)
}

// NewScope shares the clock but isolates samples and their lifetime.
func (s *Store) NewScope() *Store {
	if s == nil {
		return NewStore(nil)
	}
	return NewStore(s.clock)
}
