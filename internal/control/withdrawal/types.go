// Package withdrawal persists and advances controlled data-plane withdrawal
// operations for planned maintenance (R-01).
package withdrawal

import (
	"errors"
	"time"
)

// Evidence kinds submitted by the ingress controller or runtime platform.
const (
	EvidenceHandoff    = "handoff"
	EvidenceIsolated   = "isolated"
	EvidenceTerminated = "terminated"
)

// Operation states. Ingress confirmation, DP draining, and instance drained
// are recorded independently and never inferred from readiness alone.
const (
	StatePending         = "Pending"
	StatePaused          = "Paused"
	StateIngressHandoff  = "IngressHandoff"
	StateIngressIsolated = "IngressIsolated"
	StateDrainIssued     = "DrainIssued"
	StateDraining        = "Draining"
	StateInstanceDrained = "InstanceDrained"
	StateTerminated      = "Terminated"
	StateExpired         = "Expired"
)

// ErrConflict indicates an idempotent identity collision or illegal transition.
var ErrConflict = errors.New("withdrawal: conflict")

// ErrNotFound indicates a missing operation.
var ErrNotFound = errors.New("withdrawal: not found")

// ErrInvalid indicates a caller-supplied argument is unusable.
var ErrInvalid = errors.New("withdrawal: invalid argument")

// ErrPaused indicates replacement must stop until coverage is restored.
var ErrPaused = errors.New("withdrawal: replacement paused")

// CreateRequest is the durable identity of one withdrawal operation.
type CreateRequest struct {
	ID                  string
	ReleaseGroup        string
	InstanceID          string
	AdmissionGeneration string
	SessionGeneration   string
	IngressCoverage     []string
	CoverageVersion     string
	// ExpiresAt bounds how long the operation may wait for confirmation.
	ExpiresAt time.Time
}

// IngressConfirmation is submitted by the authorized ingress controller.
type IngressConfirmation struct {
	RequestID       string
	CoverageVersion string
	Evidence        string // handoff | isolated
	ConfirmedAt     time.Time
	// IncompleteCoverage pauses replacement instead of advancing drain.
	IncompleteCoverage bool
}

// TerminationConfirmation is a trusted platform proof that the instance exited.
type TerminationConfirmation struct {
	RequestID   string
	Evidence    string // terminated
	ConfirmedAt time.Time
}

// DrainReport is reported by the data plane over the control sync stream.
type DrainReport struct {
	WithdrawalID        string
	InstanceID          string
	SessionGeneration   string
	AdmissionGeneration string
	Draining            bool
	InstanceDrained     bool
	ForceCancelCount    int64
	ReportedAt          time.Time
}

// Operation is the authoritative withdrawal record.
type Operation struct {
	ID                   string    `json:"id"`
	ReleaseGroup         string    `json:"releaseGroup"`
	InstanceID           string    `json:"instanceId"`
	AdmissionGeneration  string    `json:"admissionGeneration"`
	SessionGeneration    string    `json:"sessionGeneration"`
	IngressCoverage      []string  `json:"ingressCoverage"`
	CoverageVersion      string    `json:"coverageVersion"`
	State                string    `json:"state"`
	Evidence             string    `json:"evidence,omitempty"`
	IngressConfirmed     bool      `json:"ingressConfirmed"`
	DataPlaneDraining    bool      `json:"dataPlaneDraining"`
	InstanceDrained      bool      `json:"instanceDrained"`
	TerminationConfirmed bool      `json:"terminationConfirmed"`
	LosslessComplete     bool      `json:"losslessComplete"`
	ClearsUnknownBlock   bool      `json:"clearsUnknownBlock"`
	ForceCancelCount     int64     `json:"forceCancelCount"`
	PausedReason         string    `json:"pausedReason,omitempty"`
	CreatedAt            time.Time `json:"createdAt"`
	UpdatedAt            time.Time `json:"updatedAt"`
	ExpiresAt            time.Time `json:"expiresAt,omitzero"`
	Events               []Event   `json:"events,omitempty"`
}

// Event is an auditable transition retained across CP takeover.
type Event struct {
	At     time.Time `json:"at"`
	Type   string    `json:"type"`
	Detail string    `json:"detail,omitempty"`
	Actor  string    `json:"actor,omitempty"`
}

// DrainCommand is issued to the data plane only after a valid handoff.
type DrainCommand struct {
	WithdrawalID        string
	InstanceID          string
	AdmissionGeneration string
	SessionGeneration   string
	ReleaseGroup        string
}

// Dispatcher sends Drain to the current control session for an instance.
type Dispatcher interface {
	IssueDrain(cmd DrainCommand) error
}

// GateClearer removes a lost member's Unknown block after isolation/termination.
type GateClearer interface {
	ClearUnknownBlock(releaseGroup, instanceID, admissionGeneration string) error
	MarkMemberDraining(releaseGroup, instanceID, sessionGeneration string) error
	RemoveDrainedMember(releaseGroup, instanceID string) error
}
