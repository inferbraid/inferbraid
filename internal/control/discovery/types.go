// Package discovery owns authoritative dynamic-discovery bindings, inventories,
// writer generations, and observation rounds in the control plane.
package discovery

import (
	"errors"
	"time"
)

var (
	// ErrRetired rejects all writes to a permanently retired binding partition.
	ErrRetired = errors.New("discovery: binding retired")
	// ErrBindingInUse prevents retirement while a warm, serving, or in-flight reference remains.
	ErrBindingInUse = errors.New("discovery: binding still referenced")
	// ErrStaleWriter rejects a writer identity or generation that is no longer trusted.
	ErrStaleWriter = errors.New("discovery: stale writer")
	// ErrWriterForbidden means the authenticated subject does not own the writer.
	ErrWriterForbidden = errors.New("discovery: writer subject denied")
	// ErrStaleInventory rejects an inventory version older than the authoritative version.
	ErrStaleInventory = errors.New("discovery: stale inventory")
	// ErrInventoryMismatch rejects a version/digest pair that is not authoritative.
	ErrInventoryMismatch = errors.New("discovery: inventory mismatch")
	// ErrNoPendingRefresh indicates that no unclaimed refresh registration exists.
	ErrNoPendingRefresh = errors.New("discovery: no pending refresh")
	// ErrQueueFull bounds unclaimed data-plane refresh registrations.
	ErrQueueFull = errors.New("discovery: refresh queue full")
	// ErrTooManyInFlight bounds concurrently claimed observation rounds.
	ErrTooManyInFlight = errors.New("discovery: too many observation rounds in flight")
	// ErrRoundInvalidated indicates that a writer handoff or retirement canceled a round.
	ErrRoundInvalidated = errors.New("discovery: observation round invalidated")
)

// BindingKey is the durable discovery partition identity. BindingID is
// immutable and Admin callers must address it directly instead of resolving a
// mutable draft pool name.
type BindingKey struct {
	Namespace string `json:"namespace"`
	PoolUID   string `json:"poolUid"`
	BindingID string `json:"bindingId"`
}

// Definition is the immutable discovery input fixed by a compiled plan.
type Definition struct {
	Source      string            `json:"source"`
	AddressMode string            `json:"addressMode,omitempty"`
	Selector    map[string]string `json:"selector,omitempty"`
}

// WriterLease identifies the only writer trusted for a binding generation.
type WriterLease struct {
	WriterID   string `json:"writerId"`
	Subject    string `json:"subject,omitempty"`
	Generation uint64 `json:"generation"`
}

// HandoffWriterRequest advances the writer generation with compare-and-swap.
type HandoffWriterRequest struct {
	ExpectedGeneration uint64
	WriterID           string
}

// Endpoint is one complete-inventory member. InstanceGeneration prevents a
// recreated process or workload from inheriting the old endpoint identity.
type Endpoint struct {
	ID                 string `json:"id"`
	InstanceGeneration string `json:"instanceGeneration"`
	Address            string `json:"address"`
}

// Inventory is the current authoritative complete endpoint set. It is runtime
// state and is never copied into configuration history.
type Inventory struct {
	Version          uint64     `json:"version"`
	Digest           string     `json:"digest"`
	WriterGeneration uint64     `json:"writerGeneration"`
	Endpoints        []Endpoint `json:"endpoints"`
	UpdatedAt        time.Time  `json:"updatedAt"`
}

// ReplaceInventoryRequest atomically verifies writer and inventory versions
// before replacing the complete set. A non-nil empty Endpoints slice is an
// explicit empty inventory and removes all endpoints immediately.
type ReplaceInventoryRequest struct {
	WriterID         string
	WriterGeneration uint64
	Version          uint64
	Endpoints        []Endpoint
}

// ReferenceKind describes why a binding must remain available.
type ReferenceKind string

const (
	ReferenceWarmup    ReferenceKind = "warmup"
	ReferenceInService ReferenceKind = "in_service"
	ReferenceInFlight  ReferenceKind = "in_flight"
)

// Reference pins an old or new binding until its owner explicitly releases it.
type Reference struct {
	ID   string        `json:"id"`
	Kind ReferenceKind `json:"kind"`
}

// RefreshRegistration is a one-time data-plane freshness request bound to its
// current control session.
type RefreshRegistration struct {
	RefreshID         string `json:"refreshId"`
	ReleaseGroup      string `json:"releaseGroup,omitempty"`
	InstanceID        string `json:"instanceId"`
	SessionGeneration string `json:"sessionGeneration"`
}

// ClaimObservationRequest lets the current trusted writer freeze one batch of
// refresh registrations.
type ClaimObservationRequest struct {
	ClaimID          string
	WriterID         string
	WriterGeneration uint64
}

// ObservationRound is a frozen observation scope. Registrations arriving
// after ClaimedAt remain pending for a later round.
type ObservationRound struct {
	RoundID          string                `json:"roundId"`
	ClaimID          string                `json:"claimId"`
	WriterGeneration uint64                `json:"writerGeneration"`
	Refreshes        []RefreshRegistration `json:"refreshes"`
	ClaimedAt        time.Time             `json:"claimedAt"`
}

// ObservationResult proves that an observation performed after claim matches
// an authoritative inventory. FullInventory replaces the current inventory;
// otherwise version and digest must match the current authoritative view.
type ObservationResult struct {
	RoundID          string
	WriterID         string
	WriterGeneration uint64
	InventoryVersion uint64
	InventoryDigest  string
	FullInventory    bool
	Endpoints        []Endpoint
}

// ObservationAck is safe to route only to the refresh registrations frozen in
// its round. Data planes must apply or already hold this exact version/digest.
type ObservationAck struct {
	RoundID        string                `json:"roundId"`
	Refreshes      []RefreshRegistration `json:"refreshes"`
	Inventory      Inventory             `json:"inventory"`
	AcknowledgedAt time.Time             `json:"acknowledgedAt"`
}

// Snapshot is the current authoritative partition view.
type Snapshot struct {
	Key           BindingKey           `json:"key"`
	Definition    Definition           `json:"definition"`
	Writer        WriterLease          `json:"writer"`
	Inventory     Inventory            `json:"inventory"`
	References    map[string]Reference `json:"references"`
	Retired       bool                 `json:"retired"`
	scopeRevision uint64
}

// Options bounds observation work and injects a clock for deterministic tests.
type Options struct {
	// MaxPendingRefreshes also bounds retained registrations until RefreshTTL.
	MaxPendingRefreshes int
	MaxRefreshBatch     int
	MaxInFlightRounds   int
	RefreshTTL          time.Duration
	ClaimTTL            time.Duration
	Now                 func() time.Time
}
