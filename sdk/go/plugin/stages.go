package plugin

import (
	"context"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

// L2Picker chooses one endpoint or a registered execution plan in one pool.
type L2Picker interface {
	Instance
	Pick(ctx context.Context, in L2DecisionInput) (PickResult, error)
}

type PickResult struct {
	CandidateID   string
	PlanType      string
	ExecutionPlan []byte
}

// L2PostScheduler acquires an attempt-scoped endpoint reservation.
type L2PostScheduler interface {
	Instance
	PostSchedule(ctx context.Context, in PostScheduleInput) (AdmitResult, error)
	RenewLease(ctx context.Context, lease Lease, idempotencyKey string) (Lease, error)
	ReleaseLease(ctx context.Context, lease Lease, idempotencyKey string) error
	OnFinish(ctx context.Context, lease Lease, reason FinishReason) error
}

type PostScheduleInput struct {
	Meta           meta.RequestMeta
	PoolID         string
	CandidateID    string
	Generation     string
	AttemptID      string
	IdempotencyKey string
}

// Transformer returns bounded host-applied changes; it cannot mutate identity,
// routing ownership, credentials, or real usage.
type Transformer interface {
	Instance
	Transform(ctx context.Context, in TransformInput) (TransformResult, error)
}

type TransformInput struct {
	Stage   string
	Headers map[string]string
	Body    []byte
	Event   *meta.ChatEvent
}

type TransformResult struct {
	Headers       map[string]string
	Body          []byte
	Event         *meta.ChatEvent
	Rejected      bool
	RejectCode    string
	RejectMessage string
}

// MetricsCollector produces generation-scoped scheduling signals in bounded
// background batches.
type MetricsCollector interface {
	Instance
	CollectSignals(ctx context.Context, in CollectSignalsInput) (SignalBatch, error)
}

type CollectSignalsInput struct {
	PoolID    string
	Endpoints []Candidate
	Cursor    string
	Limit     int
}

type SignalBatch struct {
	Signals []Signal
	Cursor  string
}

type Signal struct {
	EndpointID      string
	Generation      string
	Name            string
	Value           float64
	Source          string
	SemanticVersion string
	SampledAt       time.Time
	ExpiresAt       time.Time
}

// UsageEvent is an observer projection of upstream-reported usage.
type UsageEvent struct {
	RequestID string
	AttemptID string
	Usage     meta.Usage
}
