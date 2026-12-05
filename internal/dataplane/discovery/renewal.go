package discovery

import (
	"fmt"
	"hash/crc32"
	"sort"
	"sync"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

// NeedReason identifies why a partition must stay renewable.
type NeedReason uint8

const (
	NeedWarmup NeedReason = 1 << iota
	NeedActive
	NeedUndrained
)

// RenewalConfig bounds refresh batching, jitter, and failure backoff.
type RenewalConfig struct {
	MaxBatch       int
	MinRetry       time.Duration
	MaxRetry       time.Duration
	RefreshAhead   time.Duration
	MaxJitter      time.Duration
	RequestTimeout time.Duration
}

type renewalState struct {
	scope        syncv1.StreamScope
	reasons      NeedReason
	nextDue      time.Time
	retryDelay   time.Duration
	failures     uint
	pendingID    string
	pendingUntil time.Time
}

// RenewalPlanner emits bounded refresh batches only for required partitions.
type RenewalPlanner struct {
	mu sync.Mutex

	view    *View
	clock   Clock
	config  RenewalConfig
	nextID  uint64
	entries map[string]*renewalState
}

// NewRenewalPlanner creates a pull-based planner suitable for an I-02 sync loop.
func NewRenewalPlanner(view *View, clock Clock, config RenewalConfig) *RenewalPlanner {
	if clock == nil {
		clock = wallClock{}
	}
	if config.MaxBatch <= 0 {
		config.MaxBatch = 16
	}
	if config.MinRetry <= 0 {
		config.MinRetry = 100 * time.Millisecond
	}
	if config.MaxRetry < config.MinRetry {
		config.MaxRetry = 30 * time.Second
	}
	if config.MaxJitter < 0 {
		config.MaxJitter = 0
	}
	if config.RequestTimeout <= 0 {
		config.RequestTimeout = 30 * time.Second
		if view != nil && view.validityCap > 0 {
			config.RequestTimeout = min(config.RequestTimeout, view.validityCap)
		}
	}
	return &RenewalPlanner{
		view: view, clock: clock, config: config,
		entries: make(map[string]*renewalState),
	}
}

// SetNeeded adds or removes one reason for refreshing a partition.
func (p *RenewalPlanner) SetNeeded(scope syncv1.StreamScope, reason NeedReason, needed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := scopeKey(scope)
	entry := p.entries[key]
	if entry == nil {
		if !needed {
			return
		}
		entry = &renewalState{scope: scope}
		p.entries[key] = entry
	}
	if needed {
		entry.reasons |= reason
		if entry.nextDue.IsZero() {
			entry.nextDue = p.clock.Now()
		}
		return
	}
	entry.reasons &^= reason
	if entry.reasons == 0 {
		if p.view != nil {
			p.view.cancelRefresh(entry.pendingID)
		}
		delete(p.entries, key)
	}
}

// SessionRotated abandons old-session refreshes and makes needed partitions
// immediately eligible under the new session generation.
func (p *RenewalPlanner) SessionRotated() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock.Now()
	for _, entry := range p.entries {
		if p.view != nil {
			p.view.cancelRefresh(entry.pendingID)
		}
		entry.pendingID = ""
		entry.nextDue = now
		entry.retryDelay = 0
		entry.failures = 0
	}
}

// Due starts up to MaxBatch refreshes whose backoff or renewal time elapsed.
func (p *RenewalPlanner) Due() []syncv1.Refresh {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.view == nil {
		return nil
	}
	keys := make([]string, 0, len(p.entries))
	for key := range p.entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	now := p.clock.Now()
	output := make([]syncv1.Refresh, 0, min(p.config.MaxBatch, len(keys)))
	for _, key := range keys {
		if len(output) == p.config.MaxBatch {
			break
		}
		entry := p.entries[key]
		if entry.pendingID != "" && !now.Before(entry.pendingUntil) {
			p.fail(entry, now)
		}
		if entry.reasons == 0 || entry.pendingID != "" || now.Before(entry.nextDue) {
			continue
		}
		p.nextID++
		id := fmt.Sprintf("refresh-%d", p.nextID)
		refresh, err := p.view.BeginRefresh(entry.scope, id)
		if err != nil {
			entry.nextDue = now.Add(p.config.MinRetry)
			entry.retryDelay = p.config.MinRetry
			continue
		}
		entry.pendingID = id
		entry.pendingUntil = now.Add(p.config.RequestTimeout)
		output = append(output, refresh)
	}
	return output
}

// Succeeded marks a refresh complete and schedules renewal before local expiry.
func (p *RenewalPlanner) Succeeded(refreshID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.byPendingID(refreshID)
	if entry == nil {
		return
	}
	entry.pendingID = ""
	entry.failures = 0
	entry.retryDelay = 0
	deadline := p.view.ValidUntil(entry.scope)
	next := deadline.Add(-p.config.RefreshAhead - p.jitter(entry.scope))
	if next.Before(p.clock.Now()) {
		next = p.clock.Now()
	}
	entry.nextDue = next
}

// Failed schedules a bounded exponential retry for one refresh.
func (p *RenewalPlanner) Failed(refreshID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.byPendingID(refreshID)
	if entry == nil {
		return
	}
	p.fail(entry, p.clock.Now())
}

func (p *RenewalPlanner) fail(entry *renewalState, now time.Time) {
	p.view.cancelRefresh(entry.pendingID)
	entry.pendingID = ""
	entry.failures++
	delay := p.config.MinRetry
	for i := uint(1); i < entry.failures && delay < p.config.MaxRetry; i++ {
		delay *= 2
	}
	if delay > p.config.MaxRetry {
		delay = p.config.MaxRetry
	}
	entry.retryDelay = delay
	entry.nextDue = now.Add(delay)
}

// Pending returns the active refresh ID for a partition.
func (p *RenewalPlanner) Pending(scope syncv1.StreamScope) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if entry := p.entries[scopeKey(scope)]; entry != nil {
		return entry.pendingID
	}
	return ""
}

// RetryDelay reports the current bounded failure delay.
func (p *RenewalPlanner) RetryDelay(scope syncv1.StreamScope) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if entry := p.entries[scopeKey(scope)]; entry != nil {
		return entry.retryDelay
	}
	return 0
}

func (p *RenewalPlanner) byPendingID(id string) *renewalState {
	if id == "" {
		return nil
	}
	for _, entry := range p.entries {
		if entry.pendingID == id {
			return entry
		}
	}
	return nil
}

func (p *RenewalPlanner) jitter(scope syncv1.StreamScope) time.Duration {
	if p.config.MaxJitter <= 0 {
		return 0
	}
	checksum := crc32.ChecksumIEEE([]byte(scopeKey(scope)))
	return time.Duration(checksum) % (p.config.MaxJitter + 1)
}
