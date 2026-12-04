package plugin

import "time"

// LeaseScope identifies which resource a lease covers.
type LeaseScope string

const (
	LeaseScopeRequest  LeaseScope = "request"
	LeaseScopePool     LeaseScope = "pool"
	LeaseScopeEndpoint LeaseScope = "endpoint"
)

// Lease is a host-tracked handle returned by Admit/RequestAdmit/PostSchedule.
type Lease struct {
	ID             string
	Scope          LeaseScope
	ResourceID     string
	ExpiresAt      time.Time
	IdempotencyKey string
}

// FinishReason explains why a request/attempt/pool lease ended.
type FinishReason string

const (
	FinishReasonCompleted FinishReason = "completed"
	FinishReasonCanceled  FinishReason = "canceled"
	FinishReasonFailed    FinishReason = "failed"
	FinishReasonTimeout   FinishReason = "timeout"
	FinishReasonSwitched  FinishReason = "switched"
)
