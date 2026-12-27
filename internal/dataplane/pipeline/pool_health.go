package pipeline

import (
	"sync"
	"time"
)

// PoolHealthOptions bounds temporary pool avoidance and half-open probing.
type PoolHealthOptions struct {
	FailureThreshold   int
	Cooldown           time.Duration
	HalfOpenProbes     int
	SuccessesToRecover int
}

func (o PoolHealthOptions) normalized() PoolHealthOptions {
	if o.FailureThreshold <= 0 {
		o.FailureThreshold = 3
	}
	if o.Cooldown <= 0 {
		o.Cooldown = 30 * time.Second
	}
	if o.HalfOpenProbes <= 0 {
		o.HalfOpenProbes = 1
	}
	if o.SuccessesToRecover <= 0 {
		o.SuccessesToRecover = 2
	}
	return o
}

type poolHealthState struct {
	failures  int
	until     time.Time
	probes    int
	successes int
}

// PoolHealth tracks transport faults so later requests avoid a failing pool
// while it cools down. Client cancellation and business rejections never enter
// this state.
type PoolHealth struct {
	mu      sync.Mutex
	now     func() time.Time
	options PoolHealthOptions
	states  map[string]*poolHealthState
}

// NewPoolHealth returns a tracker with bounded half-open probing.
func NewPoolHealth(options PoolHealthOptions) *PoolHealth {
	return &PoolHealth{
		now: time.Now, options: options.normalized(),
		states: make(map[string]*poolHealthState),
	}
}

// Available checks eligibility without reserving a probe.
func (h *PoolHealth) Available(poolID string) bool {
	if h == nil {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.availableLocked(h.states[poolID])
}

func (h *PoolHealth) availableLocked(s *poolHealthState) bool {
	return s == nil || s.until.IsZero() || (!h.now().Before(s.until) && s.probes < h.options.HalfOpenProbes)
}

// Decision copies share one attempt. The state pointer identifies its generation.
type poolAttempt struct {
	health *PoolHealth
	id     string
	state  *poolHealthState
}

func (h *PoolHealth) acquire(id string) (*poolAttempt, bool) {
	if h == nil {
		return nil, true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.states[id]
	if !h.availableLocked(s) {
		return nil, false
	}
	if s == nil {
		s = &poolHealthState{}
		h.states[id] = s
	}
	if !s.until.IsZero() {
		s.probes++
	}
	return &poolAttempt{health: h, id: id, state: s}, true
}

type poolOutcome int

const (
	poolNeutral poolOutcome = iota
	poolFault
	poolSuccess
)

func (a *poolAttempt) settle(outcome poolOutcome) {
	if a == nil {
		return
	}
	h := a.health
	h.mu.Lock()
	defer h.mu.Unlock()
	s := a.state
	a.state = nil
	if s == nil || h.states[a.id] != s {
		return
	}
	probing := !s.until.IsZero()
	if probing {
		s.probes--
	}
	switch outcome {
	case poolFault:
		s.successes = 0
		s.failures++
		if probing || s.failures >= h.options.FailureThreshold {
			h.states[a.id] = &poolHealthState{until: h.now().Add(h.options.Cooldown)}
		}
	case poolSuccess:
		if !probing && s.failures == 0 {
			return
		}
		s.successes++
		if s.successes >= h.options.SuccessesToRecover {
			if probing {
				h.states[a.id] = &poolHealthState{}
			} else {
				s.failures, s.successes = 0, 0
			}
		}
	}
}
