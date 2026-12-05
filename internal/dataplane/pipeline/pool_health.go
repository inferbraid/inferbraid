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
	cooling   bool
	halfOpen  bool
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

// Available reports whether a new request may select the pool. An expired
// cooldown permits one bounded half-open probe rather than a full recovery.
func (h *PoolHealth) Available(poolID string) bool {
	if h == nil {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.states[poolID]
	if state == nil || (!state.cooling && !state.halfOpen) {
		return true
	}
	if state.cooling {
		if h.now().Before(state.until) {
			return false
		}
		state.cooling = false
		state.halfOpen = true
		state.until = time.Time{}
		state.probes = 0
		state.successes = 0
	}
	if state.probes >= h.options.HalfOpenProbes {
		return false
	}
	state.probes++
	return true
}

// RecordFailure records a transport fault. Repeated failure during cooldown
// restarts the cooldown; a half-open probe failure also restarts it.
func (h *PoolHealth) RecordFailure(poolID string) {
	if h == nil || poolID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.stateLocked(poolID)
	state.failures++
	if state.failures >= h.options.FailureThreshold {
		state.cooling = true
		state.halfOpen = false
		state.until = h.now().Add(h.options.Cooldown)
		state.probes = 0
		state.successes = 0
	}
}

// RecordSuccess clears a cooling state after bounded successful half-open
// probes. Successful traffic never increments failure counters.
func (h *PoolHealth) RecordSuccess(poolID string) {
	if h == nil || poolID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.stateLocked(poolID)
	if !state.cooling && state.failures == 0 {
		return
	}
	state.successes++
	if state.successes >= h.options.SuccessesToRecover {
		state.failures = 0
		state.cooling = false
		state.halfOpen = false
		state.until = time.Time{}
		state.probes = 0
		state.successes = 0
	}
}

func (h *PoolHealth) stateLocked(poolID string) *poolHealthState {
	state := h.states[poolID]
	if state == nil {
		state = &poolHealthState{}
		h.states[poolID] = state
	}
	return state
}
