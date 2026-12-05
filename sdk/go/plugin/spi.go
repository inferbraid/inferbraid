package plugin

import (
	"context"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

// Factory constructs a plugin instance from validated config.
type Factory interface {
	Manifest() Manifest
	Create(ctx context.Context, cfg []byte) (Instance, error)
}

// Instance is a preheated plugin handle owned by the host.
type Instance interface {
	Close(ctx context.Context) error
}

// Authenticator determines trusted identity.
type Authenticator interface {
	Instance
	Authenticate(ctx context.Context, in AuthInput) (AuthResult, error)
}

// AuthInput is the projected caller credential view.
type AuthInput struct {
	Headers map[string]string
	Query   map[string]string
}

// AuthResult is returned by Auth stages.
type AuthResult struct {
	Subject       meta.Subject
	Attrs         meta.Attrs
	AllowedModels *[]string // nil = no restriction; empty = grant none
	// CredentialHeaders lists additional caller headers the host must never
	// forward to an inference upstream. It may only remove headers.
	CredentialHeaders []string
	Rejected          bool
	RejectCode        string
	RejectMessage     string
}

// RequestAdmittor performs once-per-request admission.
type RequestAdmittor interface {
	Instance
	RequestAdmit(ctx context.Context, in RequestAdmitInput) (AdmitResult, error)
	RenewLease(ctx context.Context, lease Lease, idempotencyKey string) (Lease, error)
	ReleaseLease(ctx context.Context, lease Lease, idempotencyKey string) error
	OnFinish(ctx context.Context, lease Lease, reason FinishReason) error
}

// RequestAdmitInput is the once-per-request admission view.
type RequestAdmitInput struct {
	Meta           meta.RequestMeta
	Subject        meta.Subject
	Attrs          meta.Attrs
	IdempotencyKey string
}

// L1Admittor acquires pool-scoped leases.
type L1Admittor interface {
	Instance
	Admit(ctx context.Context, in PoolAdmitInput) (AdmitResult, error)
	RenewLease(ctx context.Context, lease Lease, idempotencyKey string) (Lease, error)
	ReleaseLease(ctx context.Context, lease Lease, idempotencyKey string) error
	OnFinish(ctx context.Context, lease Lease, reason FinishReason) error
}

// PoolAdmitInput is pool admission input.
type PoolAdmitInput struct {
	Meta           meta.RequestMeta
	Subject        meta.Subject
	PoolID         string
	IdempotencyKey string
}

// AdmitResult is shared by request/pool/endpoint admission.
type AdmitResult struct {
	Lease         *Lease
	Rejected      bool
	RejectCode    string
	RejectMessage string
	NoCapacity    bool
}

// L1Matcher produces routing preferences.
type L1Matcher interface {
	Instance
	Match(ctx context.Context, in L1DecisionInput) (MatchResult, error)
}

// L1Filterer shrinks pool candidates.
type L1Filterer interface {
	Instance
	Filter(ctx context.Context, in L1DecisionInput) (FilterResult, error)
}

// L1Selector chooses one pool.
type L1Selector interface {
	Instance
	Select(ctx context.Context, in L1DecisionInput) (SelectResult, error)
}

// L1DecisionInput is the L1 decision view.
type L1DecisionInput struct {
	Meta       meta.RequestMeta
	Subject    meta.Subject
	Attrs      meta.Attrs
	Candidates []Candidate
}

// Candidate is a pool or endpoint identity in a decision snapshot.
type Candidate struct {
	ID         string
	Generation string
	Attrs      map[string]string
}

// MatchResult carries soft preferences.
type MatchResult struct {
	PreferredIDs []string
}

// FilterResult returns a reduced candidate set.
type FilterResult struct {
	CandidateIDs []string
}

// SelectResult chooses a single candidate.
type SelectResult struct {
	CandidateID string
}

// L1FailOverer proposes the next pool after a failed attempt.
type L1FailOverer interface {
	Instance
	Failover(ctx context.Context, in FailoverInput) (FailoverResult, error)
}

// FailoverInput describes a failed pool attempt.
type FailoverInput struct {
	Meta         meta.RequestMeta
	Subject      meta.Subject
	FailedPoolID string
	FailureKind  string
}

// FailoverResult names the next pool, if any.
type FailoverResult struct {
	NextPoolID string
}

// L2Filterer shrinks endpoint candidates inside one pool.
type L2Filterer interface {
	Instance
	Filter(ctx context.Context, in L2DecisionInput) (FilterResult, error)
}

// L2Scorer scores endpoints in one pool.
type L2Scorer interface {
	Instance
	Score(ctx context.Context, in L2DecisionInput) (ScoreResult, error)
}

// L2DecisionInput is a pool-local endpoint decision view.
type L2DecisionInput struct {
	PoolID     string
	Meta       meta.RequestMeta
	Candidates []Candidate
	// AggregatedScores is the host-computed weighted aggregation of all L2
	// Score results for this decision. Scores are ordered by Stage order and
	// contain only authorized candidate IDs in [0,1]. Optional scores that
	// could not be evaluated are absent rather than zero.
	AggregatedScores []CandidateScore
}

// L2ScoreInput is kept as an alias for compatibility with early drafts.
type L2ScoreInput = L2DecisionInput

// ScoreResult contains per-candidate scores.
type ScoreResult struct {
	Scores []CandidateScore
}

// CandidateScore pairs a candidate with an explicit score.
type CandidateScore struct {
	CandidateID string
	Score       float64
}

// Observer consumes async events.
type Observer interface {
	Instance
	ConsumeEvents(ctx context.Context, batch EventBatch) (EventAck, error)
}

// EventBatch is a bounded async observation batch.
type EventBatch struct {
	Events []Event
}

// Event is a desensitized observation record.
type Event struct {
	ID        string
	RequestID string
	AttemptID string
	Type      string
	Payload   map[string]any
}

// EventAck reports batch processing outcome.
type EventAck struct {
	Accepted int
	Dropped  int
}

// UpstreamExecutor executes a validated upstream plan via host transport.
type UpstreamExecutor interface {
	Instance
	Execute(ctx context.Context, in ExecuteInput) (ExecuteResult, error)
}

// ExecuteInput is a verified execution request.
type ExecuteInput struct {
	PlanType         string
	PlanVersion      string
	TargetID         string
	TargetGeneration string
	AttemptID        string
	Headers          map[string]string
	Body             []byte
}

// SendState reports whether upstream bytes may have been sent.
type SendState string

const (
	SendStateNotSent SendState = "upstream_not_sent"
	SendStateSent    SendState = "upstream_sent"
	SendStateUnknown SendState = "upstream_send_unknown"
)

// SendEvidence records transport evidence used by the kernel's replay policy.
// Only AllStepsNotSent permits reporting SendStateNotSent.
type SendEvidence struct {
	State           SendState `json:"state"`
	AllStepsNotSent bool      `json:"allStepsNotSent"`
	BytesWritten    *int64    `json:"bytesWritten,omitempty"`
	LastStep        string    `json:"lastStep,omitempty"`
}

// ExecuteResult reports transport outcome.
type ExecuteResult struct {
	SendState    SendState // Deprecated: use SendEvidence.
	SendEvidence SendEvidence
	StatusCode   int
	Headers      map[string]string
	Body         []byte
}
