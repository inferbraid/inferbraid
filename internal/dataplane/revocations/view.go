// Package revocations maintains the data-plane-local revocation view and
// targeted in-flight cancellation.
package revocations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

var (
	// ErrStaleSession means a refresh belongs to a replaced control session.
	ErrStaleSession = errors.New("dataplane revocations: stale control session")
	// ErrStaleRefresh means a refresh would replace a newer local watermark.
	ErrStaleRefresh = errors.New("dataplane revocations: stale refresh")
	// ErrStaleWatermark prevents an old snapshot from lowering local state.
	ErrStaleWatermark = errors.New("dataplane revocations: stale watermark")
	// ErrRevoked means the immutable version cannot be used for a new attempt.
	ErrRevoked = errors.New("dataplane revocations: version revoked")
	// ErrExpired means the local authoritative view is missing or expired.
	ErrExpired = errors.New("dataplane revocations: local view expired")
)

// Clock is the time source for freshness and hard revocation deadlines.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

type pendingRefresh struct {
	id        string
	session   string
	startedAt time.Time
	watermark uint64
}

const (
	refreshRetryDelay = 250 * time.Millisecond
	refreshTimeout    = 5 * time.Second
)

// View is a monotonic local revocation view for one release group.
type View struct {
	mu sync.Mutex

	group            string
	clock            Clock
	validityCap      time.Duration
	strict           bool
	session          string
	watermark        uint64
	known            bool
	records          map[string]syncv1.RevocationRecord
	validUntil       time.Time
	pending          *pendingRefresh
	lastRefreshStart time.Time
	refreshedSession string

	nextStream uint64
	streams    map[string]map[uint64]context.CancelCauseFunc
	deadlineID map[string]uint64
}

// NewView constructs an initially unknown view.
func NewView(group string, clock Clock, validityCap time.Duration) *View {
	if clock == nil {
		clock = wallClock{}
	}
	return &View{
		group: group, clock: clock, validityCap: max(validityCap, 0),
		records:    make(map[string]syncv1.RevocationRecord),
		streams:    make(map[string]map[uint64]context.CancelCauseFunc),
		deadlineID: make(map[string]uint64),
	}
}

// NewStrictView cancels tracked uses immediately on any applied revocation.
// The split host lacks backend receipt and exclusive-lease evidence for grace.
func NewStrictView(group string, clock Clock, capDuration time.Duration) *View {
	v := NewView(group, clock, capDuration)
	v.strict = true
	return v
}

// BeginSession rotates the refresh generation without discarding already
// applied monotonic facts.
func (v *View) BeginSession(sessionGeneration string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.session = sessionGeneration
	v.pending = nil
	v.lastRefreshStart = time.Time{}
}

// ApplyPush applies ordinary revocations immediately without extending freshness.
func (v *View) ApplyPush(snapshot syncv1.RevocationSnapshot) error {
	return v.ApplyPushForSession(snapshot, "")
}

// ApplyPushForSession applies an ordinary push only when it belongs to the
// current control session. An old session's push must not restore state.
func (v *View) ApplyPushForSession(snapshot syncv1.RevocationSnapshot, sessionGeneration string) error {
	return v.apply(snapshot, sessionGeneration, time.Time{}, false)
}

// ApplySnapshot applies a session-bound full snapshot from the sync stream.
func (v *View) ApplySnapshot(message syncv1.Snapshot) error {
	if message.SessionGeneration == "" {
		return ErrStaleSession
	}
	if message.Scope.Kind != syncv1.StreamRevocations ||
		message.Scope.ReleaseGroup != v.group {
		return fmt.Errorf("dataplane revocations: snapshot scope mismatch")
	}
	if message.Digest != syncv1.Digest(message.Payload) {
		return fmt.Errorf("dataplane revocations: snapshot digest mismatch")
	}
	var snapshot syncv1.RevocationSnapshot
	if err := json.Unmarshal(message.Payload, &snapshot); err != nil {
		return fmt.Errorf("dataplane revocations: decode snapshot: %w", err)
	}
	if message.Version != strconv.FormatUint(snapshot.Watermark, 10) {
		return fmt.Errorf("dataplane revocations: snapshot version mismatch")
	}
	return v.ApplyPushForSession(snapshot, message.SessionGeneration)
}

// Session returns the currently accepted control-session generation.
func (v *View) Session() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.session
}

// BeginRefresh records a local t0 for an authoritative consistent read.
func (v *View) BeginRefresh(refreshID string) (syncv1.Refresh, error) {
	if refreshID == "" {
		return syncv1.Refresh{}, fmt.Errorf("dataplane revocations: empty refresh ID")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.session == "" {
		return syncv1.Refresh{}, ErrStaleSession
	}
	v.lastRefreshStart = v.clock.Now()
	v.pending = &pendingRefresh{
		id: refreshID, session: v.session, startedAt: v.lastRefreshStart, watermark: v.watermark,
	}
	return syncv1.Refresh{
		RefreshID: refreshID,
		Scope: syncv1.StreamScope{
			Kind: syncv1.StreamRevocations, ReleaseGroup: v.group,
		},
		Version:           strconv.FormatUint(v.watermark, 10),
		SessionGeneration: v.session,
	}, nil
}

// ApplyRefresh applies a validated authoritative snapshot and extends
// freshness from the matching refresh's local t0.
func (v *View) ApplyRefresh(result syncv1.RefreshResult) error {
	v.mu.Lock()
	pending := v.pending
	if pending == nil || pending.id != result.RefreshID || pending.session != v.session ||
		result.SessionGeneration != v.session ||
		result.Scope.Kind != syncv1.StreamRevocations ||
		result.Scope.ReleaseGroup != v.group {
		v.mu.Unlock()
		return ErrStaleSession
	}
	v.pending = nil
	v.mu.Unlock()

	if result.Snapshot == nil || result.Digest != syncv1.Digest(result.Snapshot) {
		return fmt.Errorf("dataplane revocations: refresh digest mismatch")
	}
	var snapshot syncv1.RevocationSnapshot
	if err := json.Unmarshal(result.Snapshot, &snapshot); err != nil {
		return fmt.Errorf("dataplane revocations: decode refresh: %w", err)
	}
	if result.Version != strconv.FormatUint(snapshot.Watermark, 10) {
		return fmt.Errorf("dataplane revocations: refresh version mismatch")
	}
	if snapshot.Watermark < pending.watermark {
		return ErrStaleRefresh
	}
	return v.apply(snapshot, result.SessionGeneration, pending.startedAt.Add(v.validityCap), true)
}

// RejectRefresh clears the rejected in-flight refresh without changing freshness.
func (v *View) RejectRefresh(generation string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.session == generation {
		v.pending = nil
	}
}

func (v *View) apply(snapshot syncv1.RevocationSnapshot, generation string, validUntil time.Time, renew bool) error {
	if snapshot.ReleaseGroup != v.group {
		return fmt.Errorf("dataplane revocations: release group mismatch")
	}
	for _, record := range snapshot.Records {
		if record.ReleaseGroup != "" && record.ReleaseGroup != v.group {
			return fmt.Errorf("dataplane revocations: record group mismatch")
		}
		if record.Kind != syncv1.RevocationKindCredential && record.Kind != syncv1.RevocationKindPlugin {
			return fmt.Errorf("dataplane revocations: unsupported record kind")
		}
		if record.VersionID == "" || record.Watermark > snapshot.Watermark {
			return fmt.Errorf("dataplane revocations: invalid record")
		}
	}

	var applied []syncv1.RevocationRecord
	v.mu.Lock()
	if generation != "" && generation != v.session {
		v.mu.Unlock()
		return ErrStaleSession
	}
	if snapshot.Watermark < v.watermark {
		v.mu.Unlock()
		return ErrStaleWatermark
	}
	for _, record := range snapshot.Records {
		if v.strict {
			record.CancelInFlight = true
			record.HardDeadline = time.Time{}
		}
		key := targetKey(record.Kind, record.VersionID)
		previous, exists := v.records[key]
		if !exists || strongerCancellation(record, previous) {
			v.records[key] = record
			applied = append(applied, record)
		}
	}
	v.watermark = snapshot.Watermark
	v.known = true
	if renew {
		v.validUntil = validUntil
		v.refreshedSession = generation
	}
	v.mu.Unlock()

	for _, record := range applied {
		v.scheduleCancellation(record)
	}
	return nil
}

// IsRevoked reports whether new use of a fixed version is forbidden.
func (v *View) IsRevoked(kind syncv1.RevocationKind, versionID string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, exists := v.records[targetKey(kind, versionID)]
	return exists
}

// CheckNewUse rejects a known revocation immediately and otherwise requires a
// fresh authoritative view before a new attempt.
func (v *View) CheckNewUse(kind syncv1.RevocationKind, versionID string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, exists := v.records[targetKey(kind, versionID)]; exists {
		return ErrRevoked
	}
	if !v.known || v.validUntil.IsZero() || !v.clock.Now().Before(v.validUntil) {
		return ErrExpired
	}
	return nil
}

// Watermark returns the highest applied authoritative watermark.
func (v *View) Watermark() uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.watermark
}

// ValidUntil returns the deadline established by a current-session refresh.
func (v *View) ValidUntil() time.Time {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.validUntil
}

// NeedsRefresh reports whether an authoritative refresh should start before
// the local view becomes unusable. A refresh already in flight is left alone.
func (v *View) NeedsRefresh(leeway time.Duration) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.clock.Now()
	if v.session == "" || (!v.lastRefreshStart.IsZero() && now.Sub(v.lastRefreshStart) < refreshRetryDelay) {
		return false
	}
	if v.pending != nil {
		if now.Sub(v.pending.startedAt) < refreshTimeout {
			return false
		}
		v.pending = nil
	}
	if !v.known || v.validUntil.IsZero() || v.refreshedSession != v.session {
		return true
	}
	if leeway < 0 {
		leeway = 0
	}
	return !now.Add(leeway).Before(v.validUntil)
}

// Fresh reports whether deadline-constrained new use is allowed.
func (v *View) Fresh() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.known && !v.validUntil.IsZero() && v.clock.Now().Before(v.validUntil)
}

// FreshForSession gates plan transitions without shortening the lifetime of
// the authoritative view already used by active requests.
func (v *View) FreshForSession(generation string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return generation != "" && generation == v.session && generation == v.refreshedSession &&
		v.clock.Now().Before(v.validUntil)
}

// Track pins a stream to one immutable credential or plugin version.
func (v *View) Track(
	parent context.Context,
	kind syncv1.RevocationKind,
	versionID string,
) (tracked context.Context, release func()) {
	ctx, cancel := context.WithCancelCause(parent)
	untrack := v.TrackCancellation(kind, versionID, cancel)
	return ctx, func() {
		untrack()
		cancel(nil)
	}
}

// TrackCancellation links a shared in-flight context to one version. Untracking
// removes that association without canceling the context.
func (v *View) TrackCancellation(
	kind syncv1.RevocationKind,
	versionID string,
	cancel context.CancelCauseFunc,
) func() {
	key := targetKey(kind, versionID)
	v.mu.Lock()
	v.nextStream++
	id := v.nextStream
	if v.streams[key] == nil {
		v.streams[key] = make(map[uint64]context.CancelCauseFunc)
	}
	v.streams[key][id] = cancel
	record, revoked := v.records[key]
	if revoked && record.CancelInFlight &&
		(record.HardDeadline.IsZero() || !v.clock.Now().Before(record.HardDeadline)) {
		cancel(ErrRevoked)
	}
	v.mu.Unlock()

	return func() {
		v.mu.Lock()
		delete(v.streams[key], id)
		if len(v.streams[key]) == 0 {
			delete(v.streams, key)
		}
		v.mu.Unlock()
	}
}

func (v *View) scheduleCancellation(record syncv1.RevocationRecord) {
	if !record.CancelInFlight {
		return
	}
	key := targetKey(record.Kind, record.VersionID)
	v.mu.Lock()
	// A stronger push may have landed between applying this fact and arming
	// its timer. Always schedule the currently strongest deadline.
	record = v.records[key]
	v.deadlineID[key]++
	id := v.deadlineID[key]
	delay := record.HardDeadline.Sub(v.clock.Now())
	if record.HardDeadline.IsZero() || delay <= 0 {
		v.cancelTargetLocked(key)
		v.mu.Unlock()
		return
	}
	v.mu.Unlock()

	deadline := v.clock.After(delay)
	go func() {
		<-deadline
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.deadlineID[key] != id {
			return
		}
		v.cancelTargetLocked(key)
	}()
}

func (v *View) cancelTargetLocked(key string) {
	for _, cancel := range v.streams[key] {
		cancel(ErrRevoked)
	}
	delete(v.streams, key)
}

func strongerCancellation(next, previous syncv1.RevocationRecord) bool {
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

func targetKey(kind syncv1.RevocationKind, versionID string) string {
	return string(kind) + "\x00" + versionID
}

type wallClock struct{}

func (wallClock) Now() time.Time                                { return time.Now() }
func (wallClock) After(duration time.Duration) <-chan time.Time { return time.After(duration) }
