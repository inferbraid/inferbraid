package revocations

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// View is a data-plane-local monotonic revocation view. Ordinary pushes apply
// facts immediately but only Renew may extend ValidUntil.
type View struct {
	mu sync.RWMutex

	releaseGroup string
	watermark    uint64
	records      map[string]Record
	validUntil   time.Time
	canceler     *StreamCanceler
}

// NewView constructs an empty local view.
func NewView(releaseGroup string, canceler *StreamCanceler) *View {
	return &View{
		releaseGroup: releaseGroup,
		records:      make(map[string]Record),
		canceler:     canceler,
	}
}

// ApplyPush applies newly known facts without extending freshness.
func (v *View) ApplyPush(snapshot Snapshot) error {
	return v.apply(snapshot, time.Time{}, false)
}

// Renew applies an authoritative consistent read and extends freshness only if
// its watermark is not behind the local view.
func (v *View) Renew(snapshot Snapshot, validUntil time.Time) error {
	return v.apply(snapshot, validUntil.UTC(), true)
}

func (v *View) apply(snapshot Snapshot, validUntil time.Time, renew bool) error {
	if snapshot.ReleaseGroup != v.releaseGroup {
		return fmt.Errorf("revocations: release group mismatch")
	}
	v.mu.Lock()
	if snapshot.Watermark < v.watermark {
		v.mu.Unlock()
		return ErrStaleWatermark
	}
	applied := make([]Record, 0, len(snapshot.Records))
	for _, record := range snapshot.Records {
		if record.ReleaseGroup != "" && record.ReleaseGroup != v.releaseGroup {
			v.mu.Unlock()
			return fmt.Errorf("revocations: record group mismatch")
		}
		if record.Kind != KindCredential && record.Kind != KindPlugin {
			v.mu.Unlock()
			return fmt.Errorf("revocations: unsupported record kind")
		}
		if record.VersionID == "" || record.Watermark > snapshot.Watermark {
			v.mu.Unlock()
			return fmt.Errorf("revocations: invalid record")
		}
		key := targetKey(record.Kind, record.VersionID)
		previous, exists := v.records[key]
		if !exists || strongerCancellation(record, previous) {
			v.records[key] = record
			applied = append(applied, record)
		}
	}
	v.watermark = snapshot.Watermark
	if renew {
		v.validUntil = validUntil
	}
	canceler := v.canceler
	v.mu.Unlock()

	if canceler != nil {
		for _, record := range applied {
			canceler.Apply(record)
		}
	}
	return nil
}

// Watermark returns the highest applied generation.
func (v *View) Watermark() uint64 {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.watermark
}

// ValidUntil returns the deadline established by the last authoritative read.
func (v *View) ValidUntil() time.Time {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.validUntil
}

// Fresh reports whether deadline-constrained use is still allowed.
func (v *View) Fresh(now time.Time) bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return !v.validUntil.IsZero() && now.Before(v.validUntil)
}

// IsRevoked checks the local monotonic view.
func (v *View) IsRevoked(kind Kind, versionID string) bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	_, exists := v.records[targetKey(kind, versionID)]
	return exists
}

func strongerCancellation(next, previous Record) bool {
	if !next.CancelInFlight {
		return false
	}
	if !previous.CancelInFlight {
		return true
	}
	if previous.HardDeadline.IsZero() {
		return false
	}
	return next.HardDeadline.IsZero() || next.HardDeadline.Before(previous.HardDeadline)
}

// Cancellation is emitted when a hard deadline cancels associated streams.
type Cancellation struct {
	Kind      Kind
	VersionID string
}

type trackedStream struct {
	cancel context.CancelFunc
}

// StreamCanceler pins in-flight work to a version and supports targeted hard
// cancellation without affecting unrelated streams.
type StreamCanceler struct {
	mu sync.Mutex

	next          uint64
	streams       map[string]map[uint64]trackedStream
	hardDeadlines map[string]time.Time
	timers        map[string]*time.Timer
	signals       chan Cancellation
}

// NewStreamCanceler constructs a targeted in-flight stream registry.
func NewStreamCanceler() *StreamCanceler {
	return &StreamCanceler{
		streams:       make(map[string]map[uint64]trackedStream),
		hardDeadlines: make(map[string]time.Time),
		timers:        make(map[string]*time.Timer),
		signals:       make(chan Cancellation, 16),
	}
}

// Track returns a derived context pinned to one immutable version.
func (c *StreamCanceler) Track(
	parent context.Context,
	kind Kind,
	versionID string,
) (trackedContext context.Context, release func()) {
	ctx, cancel := context.WithCancel(parent)
	key := targetKey(kind, versionID)
	c.mu.Lock()
	c.next++
	id := c.next
	streams := c.streams[key]
	if streams == nil {
		streams = make(map[uint64]trackedStream)
		c.streams[key] = streams
	}
	streams[id] = trackedStream{cancel: cancel}
	deadline, hard := c.hardDeadlines[key]
	if hard && (deadline.IsZero() || !time.Now().Before(deadline)) {
		cancel()
	}
	c.mu.Unlock()

	var once sync.Once
	release = func() {
		once.Do(func() {
			c.mu.Lock()
			if streams := c.streams[key]; streams != nil {
				delete(streams, id)
				if len(streams) == 0 {
					delete(c.streams, key)
				}
			}
			c.mu.Unlock()
			cancel()
		})
	}
	return ctx, release
}

// Apply schedules or immediately performs hard cancellation for one target.
func (c *StreamCanceler) Apply(record Record) {
	if !record.CancelInFlight {
		return
	}
	key := targetKey(record.Kind, record.VersionID)
	c.mu.Lock()
	current, exists := c.hardDeadlines[key]
	deadline := record.HardDeadline
	if exists {
		switch {
		case current.IsZero() || deadline.IsZero():
			deadline = time.Time{}
		case current.Before(deadline):
			deadline = current
		}
	}
	c.hardDeadlines[key] = deadline
	if timer := c.timers[key]; timer != nil {
		timer.Stop()
		delete(c.timers, key)
	}
	if deadline.IsZero() || !time.Now().Before(deadline) {
		c.cancelTargetLocked(record.Kind, record.VersionID)
		c.mu.Unlock()
		return
	}
	c.timers[key] = time.AfterFunc(time.Until(deadline), func() {
		c.mu.Lock()
		delete(c.timers, key)
		c.cancelTargetLocked(record.Kind, record.VersionID)
		c.mu.Unlock()
	})
	c.mu.Unlock()
}

// Cancellations exposes a bounded signal channel for hosts that need auditing
// or transport-specific stream teardown in addition to context cancellation.
func (c *StreamCanceler) Cancellations() <-chan Cancellation {
	return c.signals
}

func (c *StreamCanceler) cancelTargetLocked(kind Kind, versionID string) {
	key := targetKey(kind, versionID)
	for id, stream := range c.streams[key] {
		stream.cancel()
		delete(c.streams[key], id)
	}
	delete(c.streams, key)
	select {
	case c.signals <- Cancellation{Kind: kind, VersionID: versionID}:
	default:
	}
}
