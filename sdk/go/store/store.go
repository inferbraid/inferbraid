// Package store defines the control-plane persistence SPI.
// Data plane code must not depend on this package.
package store

import (
	"context"
	"errors"
)

// ErrConflict indicates an optimistic concurrency or CAS failure.
var ErrConflict = errors.New("store: conflict")

// ErrNotFound indicates a missing object.
var ErrNotFound = errors.New("store: not found")

// Store is the control-plane authoritative persistence interface.
type Store interface {
	// Name returns the driver identity (sqlite/postgres/mysql).
	Name() string
	// Close releases driver resources.
	Close(ctx context.Context) error
	// Snapshot returns a consistent read of a logical object.
	Snapshot(ctx context.Context, key Key) (Object, error)
	// Txn executes fn inside a transaction.
	Txn(ctx context.Context, fn func(tx Txn) error) error
}

// ListFilter selects objects for a redacted Admin snapshot listing.
// Empty Namespace or Kind matches all values for that field.
type ListFilter struct {
	Namespace string
	Kind      string
}

// Lister is an optional Store capability used by Admin snapshot export.
type Lister interface {
	List(ctx context.Context, filter ListFilter) ([]Object, error)
}

// Reader is the consistent logical read subset.
type Reader interface {
	Snapshot(ctx context.Context, key Key) (Object, error)
}

// Writer is the transactional write subset.
type Writer interface {
	Txn(ctx context.Context, fn func(tx Txn) error) error
}

// Notifier is an optional wake-up channel. Notifications are hints only;
// consumers must recover missed events by reading authoritative state.
type Notifier interface {
	Subscribe(ctx context.Context, after Cursor, filter NotifyFilter) (Subscription, error)
}

// Cursor is opaque and meaningful only to one Store driver.
type Cursor string

type NotifyFilter struct {
	Namespace string
	Kinds     []string
}

type Notification struct {
	Cursor Cursor
	Key    Key
	Type   NotificationType
}

type NotificationType string

const (
	NotificationPut     NotificationType = "put"
	NotificationDelete  NotificationType = "delete"
	NotificationRelease NotificationType = "release"
)

// Subscription is bounded by the implementation. A closed Events channel
// requires callers to resubscribe and reconcile through Snapshot.
type Subscription interface {
	Events() <-chan Notification
	Close() error
}

// Key addresses a logical store object.
type Key struct {
	Namespace string
	Kind      string
	Name      string
}

// Object is a versioned logical record.
type Object struct {
	Key      Key
	Revision string
	Payload  []byte
}

// Txn is a transactional write handle.
type Txn interface {
	Get(ctx context.Context, key Key) (Object, error)
	Put(ctx context.Context, obj Object, expectedRevision string) error
	Delete(ctx context.Context, key Key, expectedRevision string) error
	// CommitReleaseAtomic validates candidate/gate state and advances the group pointer.
	// Drivers that do not yet implement release commits may return ErrNotSupported.
	CommitReleaseAtomic(ctx context.Context, req CommitReleaseRequest) (CommitReleaseResult, error)
}

// CompareAndSwapper is the explicit logical CAS subset implemented by Txn.
type CompareAndSwapper interface {
	Put(ctx context.Context, obj Object, expectedRevision string) error
	Delete(ctx context.Context, key Key, expectedRevision string) error
}

// ReleaseCommitter is the atomic release transition subset implemented by Txn.
type ReleaseCommitter interface {
	CommitReleaseAtomic(ctx context.Context, req CommitReleaseRequest) (CommitReleaseResult, error)
}

// ErrNotSupported indicates an optional store capability is unavailable.
var ErrNotSupported = errors.New("store: not supported")

// CommitReleaseRequest is the atomic publish commit payload.
type CommitReleaseRequest struct {
	ReleaseGroup   string
	ReleaseID      string
	BaseRevision   string
	CandidateRev   string
	PlanDigest     string
	GateMemberACKs map[string]string // memberID -> sessionGeneration
}

// CommitReleaseResult is returned after a successful atomic commit.
type CommitReleaseResult struct {
	DesiredRevision string
	Committed       bool
}
