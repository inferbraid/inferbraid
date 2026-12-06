// Package discovery maintains data-plane-local, independently versioned
// control, endpoint, and revocation stream views.
package discovery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

var (
	// ErrGap means a delta did not follow the local cursor.
	ErrGap = errors.New("discovery: stream gap")
	// ErrStaleSession means a message belongs to a replaced control session.
	ErrStaleSession = errors.New("discovery: stale control session")
	// ErrStaleRefresh means an authoritative result would replace newer data.
	ErrStaleRefresh = errors.New("discovery: stale refresh")
	// ErrStaleInventory means an endpoint update regresses or conflicts with the local inventory.
	ErrStaleInventory = errors.New("discovery: stale endpoint inventory")
	// ErrUnknown means the partition has never received an authoritative view.
	ErrUnknown = errors.New("discovery: local view unknown")
	// ErrExpired means freshness required for a new attempt has elapsed.
	ErrExpired = errors.New("discovery: local view expired")
	// ErrNoEligibleTarget means a known view has no locally usable endpoint.
	ErrNoEligibleTarget = errors.New("discovery: no eligible target")
)

// Clock is the monotonic time source used for local freshness anchors.
type Clock interface {
	Now() time.Time
}

// Partition is one known local stream view. A non-nil empty Payload is a known
// empty view and is distinct from a missing partition.
type Partition struct {
	Scope      syncv1.StreamScope
	Baseline   string
	Version    string
	Digest     string
	Payload    []byte
	ValidUntil time.Time
}

type refreshAttempt struct {
	scope             syncv1.StreamScope
	sessionGeneration string
	startedAt         time.Time
	version           string
	digest            string
}

// View holds independent cursors and freshness for every stream partition.
type View struct {
	mu sync.RWMutex

	clock       Clock
	validityCap time.Duration
	session     string
	partitions  map[string]Partition
	refreshes   map[string]refreshAttempt
}

// NewView constructs an initially unknown local view.
func NewView(clock Clock, validityCap time.Duration) *View {
	if clock == nil {
		clock = wallClock{}
	}
	return &View{
		clock:       clock,
		validityCap: max(validityCap, 0),
		partitions:  make(map[string]Partition),
		refreshes:   make(map[string]refreshAttempt),
	}
}

// BeginSession rotates the accepted control-session generation. Existing
// applied data keeps its original local deadline, but old refreshes cannot
// extend it.
func (v *View) BeginSession(sessionGeneration string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.session = sessionGeneration
	v.refreshes = make(map[string]refreshAttempt)
}

// ApplySnapshot applies an ordinary complete push without extending freshness.
// Exact duplicates are ignored.
func (v *View) ApplySnapshot(message syncv1.Snapshot) (*syncv1.Resync, error) {
	if err := validateScope(message.Scope); err != nil {
		return nil, err
	}
	if message.Baseline == "" || message.Version == "" {
		return nil, fmt.Errorf("discovery: incomplete snapshot cursor")
	}
	if message.Digest != Digest(message.Payload) {
		return nil, fmt.Errorf("discovery: snapshot digest mismatch")
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.validateSessionLocked(message.SessionGeneration); err != nil {
		return nil, err
	}
	key := scopeKey(message.Scope)
	current, exists := v.partitions[key]
	if err := validateInventoryUpdate(message.Scope, current, message.Version, message.Digest); err != nil {
		return nil, err
	}
	if exists && current.Baseline == message.Baseline &&
		current.Version == message.Version && current.Digest == message.Digest {
		return nil, nil
	}
	v.partitions[key] = Partition{
		Scope: message.Scope, Baseline: message.Baseline,
		Version: message.Version, Digest: message.Digest,
		Payload: cloneKnown(message.Payload), ValidUntil: current.ValidUntil,
	}
	return nil, nil
}

// ApplyDelta applies a replacement payload only when it exactly follows this
// partition's baseline and version. A gap requests resync of this scope only.
func (v *View) ApplyDelta(message syncv1.Delta) (*syncv1.Resync, error) {
	if err := validateScope(message.Scope); err != nil {
		return nil, err
	}
	if message.Baseline == "" || message.PreviousVersion == "" || message.Version == "" {
		return nil, fmt.Errorf("discovery: incomplete delta cursor")
	}
	if message.Digest != Digest(message.Payload) {
		return nil, fmt.Errorf("discovery: delta digest mismatch")
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if err := v.validateSessionLocked(message.SessionGeneration); err != nil {
		return nil, err
	}
	key := scopeKey(message.Scope)
	current, exists := v.partitions[key]
	if exists && current.Baseline == message.Baseline &&
		current.Version == message.Version && current.Digest == message.Digest {
		return nil, nil
	}
	if !exists || current.Baseline != message.Baseline ||
		current.Version != message.PreviousVersion {
		return &syncv1.Resync{
			Scope: message.Scope, KnownBaseline: current.Baseline,
			KnownVersion: current.Version, Reason: "cursor_gap",
			SessionGeneration: v.session,
		}, ErrGap
	}
	if err := validateInventoryUpdate(message.Scope, current, message.Version, message.Digest); err != nil {
		return nil, err
	}
	v.partitions[key] = Partition{
		Scope: message.Scope, Baseline: message.Baseline,
		Version: message.Version, Digest: message.Digest,
		Payload: cloneKnown(message.Payload), ValidUntil: current.ValidUntil,
	}
	return nil, nil
}

// BeginRefresh records the local monotonic t0 used for the validity cap.
func (v *View) BeginRefresh(scope syncv1.StreamScope, refreshID string) (syncv1.Refresh, error) {
	if err := validateScope(scope); err != nil {
		return syncv1.Refresh{}, err
	}
	if refreshID == "" {
		return syncv1.Refresh{}, fmt.Errorf("discovery: empty refresh ID")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.session == "" {
		return syncv1.Refresh{}, ErrStaleSession
	}
	current := v.partitions[scopeKey(scope)]
	v.refreshes[refreshID] = refreshAttempt{
		scope: scope, sessionGeneration: v.session, startedAt: v.clock.Now(),
		version: current.Version, digest: current.Digest,
	}
	return syncv1.Refresh{
		RefreshID: refreshID, Scope: scope, Version: current.Version,
		SessionGeneration: v.session,
	}, nil
}

func (v *View) cancelRefresh(refreshID string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.refreshes, refreshID)
}

// ApplyRefresh validates and applies an authoritative result, then extends
// freshness from the recorded local t0 rather than receipt time.
func (v *View) ApplyRefresh(result syncv1.RefreshResult) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	attempt, ok := v.refreshes[result.RefreshID]
	if !ok || attempt.sessionGeneration != v.session ||
		result.SessionGeneration != v.session || result.Scope != attempt.scope {
		return ErrStaleSession
	}
	delete(v.refreshes, result.RefreshID)
	deadline := attempt.startedAt.Add(v.validityCap)
	if !v.clock.Now().Before(deadline) {
		return ErrStaleRefresh
	}
	key := scopeKey(result.Scope)
	current, exists := v.partitions[key]
	if exists && (current.Version != attempt.version || current.Digest != attempt.digest) &&
		(current.Version != result.Version || current.Digest != result.Digest) {
		return ErrStaleRefresh
	}

	if result.Snapshot != nil {
		if result.Version == "" || result.Digest != Digest(result.Snapshot) {
			return fmt.Errorf("discovery: refresh digest mismatch")
		}
		if err := validateInventoryUpdate(result.Scope, current, result.Version, result.Digest); err != nil {
			if errors.Is(err, ErrStaleInventory) {
				return fmt.Errorf("%w: %w", ErrStaleRefresh, err)
			}
			return err
		}
		current = Partition{
			Scope: result.Scope, Baseline: result.Version, Version: result.Version,
			Digest: result.Digest, Payload: cloneKnown(result.Snapshot),
			ValidUntil: current.ValidUntil,
		}
	} else if !exists || current.Version != result.Version || current.Digest != result.Digest {
		return ErrStaleRefresh
	}
	current.ValidUntil = deadline
	v.partitions[key] = current
	return nil
}

// Partition returns an isolated copy and whether the partition is known.
func (v *View) Partition(scope syncv1.StreamScope) (Partition, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	partition, ok := v.partitions[scopeKey(scope)]
	partition.Payload = cloneKnown(partition.Payload)
	return partition, ok
}

// ValidUntil returns the deadline set by the last valid authoritative refresh.
func (v *View) ValidUntil(scope syncv1.StreamScope) time.Time {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.partitions[scopeKey(scope)].ValidUntil
}

// Fresh reports whether new attempts may use this partition.
func (v *View) Fresh(scope syncv1.StreamScope) bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	deadline := v.partitions[scopeKey(scope)].ValidUntil
	return !deadline.IsZero() && v.clock.Now().Before(deadline)
}

// Endpoint is the locally usable projection of one discovered endpoint.
type Endpoint struct {
	ID         string            `json:"id"`
	Generation string            `json:"generation"`
	Address    string            `json:"address"`
	Attrs      map[string]string `json:"attrs,omitempty"`
}

type inventory struct {
	Endpoints []Endpoint `json:"endpoints"`
}

// ExpiryMode controls explicitly configured last-inventory behavior.
type ExpiryMode uint8

const (
	// Strict blocks new attempts after discovery expiry.
	Strict ExpiryMode = iota
	// LastInventory permits locally healthy endpoints but makes no bounded-drain claim.
	LastInventory
)

// AttemptView is the endpoint set eligible for one new attempt.
type AttemptView struct {
	Endpoints    []Endpoint
	BoundedDrain bool
}

// ForNewAttempt returns a point-in-time endpoint projection.
func (v *View) ForNewAttempt(
	scope syncv1.StreamScope,
	mode ExpiryMode,
	locallyHealthy func(Endpoint) bool,
) (AttemptView, error) {
	partition, known := v.Partition(scope)
	if !known {
		return AttemptView{}, ErrUnknown
	}
	// Compute freshness from the same partition copy as the endpoints; a
	// concurrent refresh must not lend its deadline to an older payload.
	fresh := !partition.ValidUntil.IsZero() && v.clock.Now().Before(partition.ValidUntil)
	if !fresh && mode != LastInventory {
		return AttemptView{}, ErrExpired
	}
	var decoded inventory
	if len(partition.Payload) != 0 {
		if err := json.Unmarshal(partition.Payload, &decoded); err != nil {
			return AttemptView{}, fmt.Errorf("discovery: decode endpoint inventory: %w", err)
		}
	}
	result := AttemptView{BoundedDrain: fresh}
	for _, endpoint := range decoded.Endpoints {
		if endpoint.ID == "" || endpoint.Generation == "" || endpoint.Address == "" {
			continue
		}
		if locallyHealthy != nil && !locallyHealthy(endpoint) {
			continue
		}
		result.Endpoints = append(result.Endpoints, endpoint)
	}
	if len(result.Endpoints) == 0 {
		return AttemptView{}, ErrNoEligibleTarget
	}
	return result, nil
}

// TrackEstablished returns a stream context intentionally independent of
// discovery freshness. Explicit revocation or lease cancellation owns teardown.
func (v *View) TrackEstablished() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

// Digest returns the canonical digest used by stream messages.
func Digest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (v *View) validateSessionLocked(generation string) error {
	if v.session == "" || generation != v.session {
		return ErrStaleSession
	}
	return nil
}

// Endpoint inventory versions are positive, canonical decimal uint64 values
// written by the authority. Unlike delta baselines, they order contents across
// full replacements and control-session rotations. Other streams are opaque.
func validateInventoryUpdate(scope syncv1.StreamScope, current Partition, version, digest string) error {
	if scope.Kind != syncv1.StreamEndpoints {
		return nil
	}
	next, err := strconv.ParseUint(version, 10, 64)
	if err != nil || next == 0 || strconv.FormatUint(next, 10) != version {
		return fmt.Errorf("discovery: invalid endpoint inventory version %q", version)
	}
	// All writes to an endpoint partition pass through this check.
	previous, _ := strconv.ParseUint(current.Version, 10, 64)
	if next < previous || (next == previous && digest != current.Digest) {
		return ErrStaleInventory
	}
	return nil
}

func validateScope(scope syncv1.StreamScope) error {
	switch scope.Kind {
	case syncv1.StreamConfig, syncv1.StreamRevocations:
		if scope.ReleaseGroup == "" {
			return fmt.Errorf("discovery: stream release group is required")
		}
	case syncv1.StreamEndpoints:
		if scope.ReleaseGroup == "" || scope.PoolUID == "" || scope.BindingID == "" {
			return fmt.Errorf("discovery: endpoint partition identity is required")
		}
	default:
		return fmt.Errorf("discovery: unsupported stream kind %q", scope.Kind)
	}
	return nil
}

func scopeKey(scope syncv1.StreamScope) string {
	return string(scope.Kind) + "\x00" + scope.ReleaseGroup + "\x00" +
		scope.PoolUID + "\x00" + scope.BindingID
}

func cloneKnown(payload []byte) []byte {
	if payload == nil {
		return []byte{}
	}
	return append([]byte{}, payload...)
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }
