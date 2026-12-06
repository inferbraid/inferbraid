package plugin

import (
	"context"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

type stagePolicy uint8

const (
	builtinStage stagePolicy = 1 << iota
	grpcStage
	wasmStage
	celStage
	skipStage
)

// stagePolicies is the SDK's stage vocabulary, carrier support, and
// optional-degradation policy. It describes the SPI, not what a specific
// deployment has made publishable.
var stagePolicies = map[Category]map[string]stagePolicy{
	CategoryProtocol: {
		StageIdentify: builtinStage, StageDecode: builtinStage, StageEncode: builtinStage,
		StageEncodeUpstream: builtinStage, StageDecodeUpstream: builtinStage,
	},
	CategoryAuth: {
		StageAuthenticate: builtinStage | grpcStage,
		StageVerify:       0, // Reserved until request-path wiring is verified.
		StageEnrich:       0,
	},
	CategoryL1: {
		StageRequestAdmit: builtinStage | grpcStage,
		StageMatch:        builtinStage | grpcStage | wasmStage | celStage | skipStage,
		StageFilter:       builtinStage | grpcStage | celStage,
		StageSelect:       builtinStage | grpcStage | wasmStage,
		StageAdmit:        builtinStage | grpcStage,
		StageFailover:     builtinStage | grpcStage | wasmStage,
		StageRenewLease:   builtinStage | grpcStage,
		StageReleaseLease: builtinStage | grpcStage,
		StageOnFinish:     builtinStage | grpcStage,
	},
	CategoryL2: {
		StageFilter:       builtinStage | grpcStage | wasmStage | celStage | skipStage,
		StageScore:        builtinStage | grpcStage | wasmStage | celStage | skipStage,
		StagePick:         builtinStage | grpcStage | wasmStage,
		StagePostSchedule: builtinStage | grpcStage,
		StageRenewLease:   builtinStage | grpcStage,
		StageReleaseLease: builtinStage | grpcStage,
		StageOnFinish:     builtinStage | grpcStage,
	},
	CategoryTransform: {
		StagePreRoute: builtinStage | grpcStage | wasmStage,
		StageUpstream: builtinStage | grpcStage | wasmStage,
		StageResponse: builtinStage | grpcStage | wasmStage,
	},
	CategoryObserver:         {StageConsumeEvents: builtinStage | grpcStage | skipStage},
	CategoryMetricsCollector: {StageCollectSignals: builtinStage | grpcStage | skipStage},
	CategoryUpstreamExecutor: {StageExecute: builtinStage},
}

// KnownStage reports whether the SPI names this stage in the given category.
// A reserved stage can be known without being supported by any carrier.
func KnownStage(category Category, stage string) bool {
	_, ok := stagePolicies[category][stage]
	return ok
}

// CarrierSupportsStage reports SPI applicability for a known stage. Live
// availability also requires a host call site and a pinned implementation.
func CarrierSupportsStage(runtime Runtime, category Category, stage string) bool {
	policy := stagePolicies[category][stage]
	switch runtime {
	case RuntimeBuiltin:
		return policy&builtinStage != 0
	case RuntimeGRPC:
		return policy&grpcStage != 0
	case RuntimeWASM:
		return policy&wasmStage != 0
	case RuntimeCEL:
		return policy&celStage != 0
	default:
		return false
	}
}

// OptionalStage reports whether a stage may degrade to a declared skip.
// Authentication, admission, hard filters and transport are never optional.
func OptionalStage(category Category, stage string) bool {
	return stagePolicies[category][stage]&skipStage != 0
}

// L2Picker chooses one endpoint or a registered execution plan in one pool.
type L2Picker interface {
	Instance
	Pick(ctx context.Context, in L2DecisionInput) (PickResult, error)
}

type PickResult struct {
	CandidateID   string
	PlanType      string
	PlanVersion   string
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
