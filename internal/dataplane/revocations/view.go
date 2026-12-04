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
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/dataplane/discovery"
)

var (
	// ErrStaleSession means a refresh belongs to a replaced control session.
	ErrStaleSession = errors.New("dataplane revocations: stale control session")
	// ErrStaleRefresh means a refresh would replace a newer local watermark.
	ErrStaleRefresh = errors.New("dataplane revocations: stale refresh")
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
	session   string
	startedAt time.Time
	watermark uint64
}

type trackedStream struct {
	cancel context.CancelFunc
}

// View is a monotonic local revocation view for one release group.
type View struct {
	mu sync.Mutex

	group       string
	clock       Clock
	validityCap time.Duration
	session     string
	watermark   uint64
	known       bool
	records     map[string]controlrev.Record
	validUntil  time.Time
	pending     map[string]pendingRefresh

	nextStream uint64
	streams    map[string]map[uint64]trackedStream
	deadlineID map[string]uint64
}

// NewView constructs an initially unknown view.
func NewView(group string, clock Clock, validityCap time.Duration) *View {
	if clock == nil {
		clock = wallClock{}
	}
	return &View{
		group: group, clock: clock, validityCap: max(validityCap, 0),
		records:    make(map[string]controlrev.Record),
		pending:    make(map[string]pendingRefresh),
		streams:    make(map[string]map[uint64]trackedStream),
		deadlineID: make(map[string]uint64),
	}
}

// BeginSession rotates the refresh generation without discarding already
// applied monotonic facts.
func (v *View) BeginSession(sessionGeneration string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.session = sessionGeneration
	v.pending = make(map[string]pendingRefresh)
}

// ApplyPush applies ordinary revocations immediately without extending freshness.
func (v *View) ApplyPush(snapshot controlrev.Snapshot) error {
	return v.apply(snapshot, time.Time{}, false)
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
	v.pending[refreshID] = pendingRefresh{
		session: v.session, startedAt: v.clock.Now(), watermark: v.watermark,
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
	pending, ok := v.pending[result.RefreshID]
	if !ok || pending.session != v.session ||
		result.SessionGeneration != v.session ||
		result.Scope.Kind != syncv1.StreamRevocations ||
		result.Scope.ReleaseGroup != v.group {
		v.mu.Unlock()
		return ErrStaleSession
	}
	delete(v.pending, result.RefreshID)
	current := v.watermark
	v.mu.Unlock()

	if result.Snapshot == nil || result.Digest != discovery.Digest(result.Snapshot) {
		return fmt.Errorf("dataplane revocations: refresh digest mismatch")
	}
	var snapshot controlrev.Snapshot
	if err := json.Unmarshal(result.Snapshot, &snapshot); err != nil {
		return fmt.Errorf("dataplane revocations: decode refresh: %w", err)
	}
	if result.Version != strconv.FormatUint(snapshot.Watermark, 10) {
		return fmt.Errorf("dataplane revocations: refresh version mismatch")
	}
	if current != pending.watermark && snapshot.Watermark != current {
		return ErrStaleRefresh
	}
	return v.apply(snapshot, pending.startedAt.Add(v.validityCap), true)
}

func (v *View) apply(snapshot controlrev.Snapshot, validUntil time.Time, renew bool) error {
	if snapshot.ReleaseGroup != v.group {
		return fmt.Errorf("dataplane revocations: release group mismatch")
	}
	for _, record := range snapshot.Records {
		if record.ReleaseGroup != "" && record.ReleaseGroup != v.group {
			return fmt.Errorf("dataplane revocations: record group mismatch")
		}
		if record.Kind != controlrev.KindCredential && record.Kind != controlrev.KindPlugin {
			return fmt.Errorf("dataplane revocations: unsupported record kind")
		}
		if record.VersionID == "" || record.Watermark > snapshot.Watermark {
			return fmt.Errorf("dataplane revocations: invalid record")
		}
	}

	var applied []controlrev.Record
	v.mu.Lock()
	if snapshot.Watermark < v.watermark {
		v.mu.Unlock()
		return controlrev.ErrStaleWatermark
	}
	for _, record := range snapshot.Records {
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
	}
	v.mu.Unlock()

	for _, record := range applied {
		v.scheduleCancellation(record)
	}
	return nil
}

// IsRevoked reports whether new use of a fixed version is forbidden.
func (v *View) IsRevoked(kind controlrev.Kind, versionID string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	_, exists := v.records[targetKey(kind, versionID)]
	return exists
}

// CheckNewUse rejects a known revocation immediately and otherwise requires a
// fresh authoritative view before a new attempt.
func (v *View) CheckNewUse(kind controlrev.Kind, versionID string) error {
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

// Fresh reports whether deadline-constrained new use is allowed.
func (v *View) Fresh() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.known && !v.validUntil.IsZero() && v.clock.Now().Before(v.validUntil)
}

// Track pins a stream to one immutable credential or plugin version.
func (v *View) Track(
	parent context.Context,
	kind controlrev.Kind,
	versionID string,
) (tracked context.Context, release func()) {
	ctx, cancel := context.WithCancel(parent)
	key := targetKey(kind, versionID)
	v.mu.Lock()
	v.nextStream++
	id := v.nextStream
	if v.streams[key] == nil {
		v.streams[key] = make(map[uint64]trackedStream)
	}
	v.streams[key][id] = trackedStream{cancel: cancel}
	record, revoked := v.records[key]
	if revoked && record.CancelInFlight &&
		(record.HardDeadline.IsZero() || !v.clock.Now().Before(record.HardDeadline)) {
		cancel()
	}
	v.mu.Unlock()

	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			v.mu.Lock()
			delete(v.streams[key], id)
			if len(v.streams[key]) == 0 {
				delete(v.streams, key)
			}
			v.mu.Unlock()
			cancel()
		})
	}
}

func (v *View) scheduleCancellation(record controlrev.Record) {
	if !record.CancelInFlight {
		return
	}
	key := targetKey(record.Kind, record.VersionID)
	v.mu.Lock()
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
	for id, stream := range v.streams[key] {
		stream.cancel()
		delete(v.streams[key], id)
	}
	delete(v.streams, key)
}

func strongerCancellation(next, previous controlrev.Record) bool {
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

func targetKey(kind controlrev.Kind, versionID string) string {
	return string(kind) + "\x00" + versionID
}

type wallClock struct{}

func (wallClock) Now() time.Time                                { return time.Now() }
func (wallClock) After(duration time.Duration) <-chan time.Time { return time.After(duration) }
