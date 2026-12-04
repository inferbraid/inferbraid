package grpccarrier

import (
	"encoding/json"
	"maps"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// CarrierContractVersion is the external gRPC contract this carrier speaks.
// Hand-written JSON framing mirrors api/plugin/v1 until protobuf generation
// is enabled for that package.
const CarrierContractVersion = "inferbraid.plugin.v1"

// Service names match api/plugin/v1/plugin.proto.
const (
	ServicePluginInfo       = "inferbraid.plugin.v1.PluginInfo"
	ServiceAuth             = "inferbraid.plugin.v1.Auth"
	ServiceL1               = "inferbraid.plugin.v1.L1"
	ServiceL2               = "inferbraid.plugin.v1.L2"
	ServiceTransform        = "inferbraid.plugin.v1.Transform"
	ServiceMetricsCollector = "inferbraid.plugin.v1.MetricsCollector"
	ServiceObserver         = "inferbraid.plugin.v1.Observer"
)

// CallContextWire is the RPC projection of plugin.CallContext.
type CallContextWire struct {
	MountID            string `json:"mountId"`
	PlanRevision       string `json:"planRevision"`
	PluginVersionID    string `json:"pluginVersionId"`
	CarrierVersionID   string `json:"carrierVersionId"`
	ConfigVersionID    string `json:"configVersionId"`
	EnvironmentVersion string `json:"environmentVersion"`
	RequestID          string `json:"requestId"`
	AttemptID          string `json:"attemptId"`
	CallID             string `json:"callId"`
	Mode               string `json:"mode"`
	DeadlineUnixMs     int64  `json:"deadlineUnixMs,omitempty"`
}

func callToWire(c plugin.CallContext) CallContextWire {
	w := CallContextWire{
		MountID:            c.MountID,
		PlanRevision:       c.PlanRevision,
		PluginVersionID:    c.PluginVersionID,
		CarrierVersionID:   c.CarrierVersionID,
		ConfigVersionID:    c.ConfigVersionID,
		EnvironmentVersion: c.EnvironmentVersion,
		RequestID:          c.RequestID,
		AttemptID:          c.AttemptID,
		CallID:             c.CallID,
		Mode:               string(c.Mode),
	}
	if !c.Deadline.IsZero() {
		w.DeadlineUnixMs = c.Deadline.UnixMilli()
	}
	return w
}

type SubjectWire struct {
	ID         string `json:"id"`
	AuthDomain string `json:"authDomain"`
}

type RequestMetaWire struct {
	OperationID          string           `json:"operationId"`
	RouteKey             string           `json:"routeKey"`
	ResponseMode         string           `json:"responseMode"`
	RequiredCapabilities []string         `json:"requiredCapabilities,omitempty"`
	EstimatedInputTokens *int64           `json:"estimatedInputTokens,omitempty"`
	ExplicitBudget       map[string]int64 `json:"explicitBudget,omitempty"`
}

func metaToWire(m meta.RequestMeta) RequestMetaWire {
	return RequestMetaWire{
		OperationID:          m.OperationID,
		RouteKey:             m.RouteKey,
		ResponseMode:         m.ResponseMode,
		RequiredCapabilities: append([]string(nil), m.RequiredCaps...),
		EstimatedInputTokens: m.EstimatedIn,
		ExplicitBudget:       cloneIntMap(m.ExplicitBudget),
	}
}

type CandidateWire struct {
	ID         string            `json:"id"`
	Generation string            `json:"generation"`
	Attrs      map[string]string `json:"attrs,omitempty"`
}

func candidatesToWire(in []plugin.Candidate) []CandidateWire {
	out := make([]CandidateWire, 0, len(in))
	for _, c := range in {
		out = append(out, CandidateWire{
			ID:         c.ID,
			Generation: c.Generation,
			Attrs:      cloneStrMap(c.Attrs),
		})
	}
	return out
}

type LeaseWire struct {
	ID             string `json:"id"`
	Scope          string `json:"scope"`
	ResourceID     string `json:"resourceId"`
	ExpiresUnixMs  int64  `json:"expiresUnixMs,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
}

func leaseToWire(l plugin.Lease) LeaseWire {
	w := LeaseWire{
		ID:             l.ID,
		Scope:          string(l.Scope),
		ResourceID:     l.ResourceID,
		IdempotencyKey: l.IdempotencyKey,
	}
	if !l.ExpiresAt.IsZero() {
		w.ExpiresUnixMs = l.ExpiresAt.UnixMilli()
	}
	return w
}

func wireToLease(w LeaseWire) plugin.Lease {
	l := plugin.Lease{
		ID:             w.ID,
		Scope:          plugin.LeaseScope(w.Scope),
		ResourceID:     w.ResourceID,
		IdempotencyKey: w.IdempotencyKey,
	}
	if w.ExpiresUnixMs > 0 {
		l.ExpiresAt = time.UnixMilli(w.ExpiresUnixMs)
	}
	return l
}

type DescribeResponse struct {
	Name                 string   `json:"name"`
	Version              string   `json:"version"`
	Category             string   `json:"category"`
	Runtime              string   `json:"runtime"`
	Stages               []string `json:"stages"`
	ContractVersion      string   `json:"contractVersion"`
	ImplementationID     string   `json:"implementationId"`
	RequiredCapabilities []string `json:"requiredCapabilities"`
	OptionalCapabilities []string `json:"optionalCapabilities"`
	Permissions          []string `json:"permissions"`
	CarrierVersion       string   `json:"carrierVersion"`
}

type ValidateConfigRequest struct {
	Config []byte `json:"config"`
}

type ValidateConfigResponse struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

type AuthRequest struct {
	Call    CallContextWire   `json:"call"`
	Headers map[string]string `json:"headers,omitempty"`
	Query   map[string]string `json:"query,omitempty"`
	Subject *SubjectWire      `json:"subject,omitempty"`
	Meta    *RequestMetaWire  `json:"meta,omitempty"`
}

type AuthResponse struct {
	Rejected      bool              `json:"rejected"`
	RejectCode    string            `json:"rejectCode,omitempty"`
	RejectMessage string            `json:"rejectMessage,omitempty"`
	Subject       *SubjectWire      `json:"subject,omitempty"`
	Attrs         map[string]string `json:"attrs,omitempty"`
	AllowedModels *[]string         `json:"allowedModels,omitempty"`
}

type AdmitRequest struct {
	Call           CallContextWire   `json:"call"`
	RequestID      string            `json:"requestId,omitempty"`
	AttemptID      string            `json:"attemptId,omitempty"`
	IdempotencyKey string            `json:"idempotencyKey"`
	PoolID         string            `json:"poolId,omitempty"`
	Subject        SubjectWire       `json:"subject"`
	Attrs          map[string]string `json:"attrs,omitempty"`
	Meta           RequestMetaWire   `json:"meta"`
}

type AdmitResponse struct {
	Rejected      bool       `json:"rejected"`
	NoCapacity    bool       `json:"noCapacity"`
	RejectCode    string     `json:"rejectCode,omitempty"`
	RejectMessage string     `json:"rejectMessage,omitempty"`
	Lease         *LeaseWire `json:"lease,omitempty"`
}

type L1DecisionRequest struct {
	Call       CallContextWire   `json:"call"`
	Subject    SubjectWire       `json:"subject"`
	Attrs      map[string]string `json:"attrs,omitempty"`
	Meta       RequestMetaWire   `json:"meta"`
	Candidates []CandidateWire   `json:"candidates"`
}

type MatchResponse struct {
	PreferredIDs []string `json:"preferredIds"`
}

type FilterResponse struct {
	CandidateIDs []string `json:"candidateIds"`
}

type SelectResponse struct {
	CandidateID string `json:"candidateId"`
}

type FailoverRequest struct {
	Call         CallContextWire `json:"call"`
	FailedPoolID string          `json:"failedPoolId"`
	FailureKind  string          `json:"failureKind"`
}

type FailoverResponse struct {
	NextPoolID string `json:"nextPoolId"`
}

type LeaseRequest struct {
	Lease          LeaseWire `json:"lease"`
	IdempotencyKey string    `json:"idempotencyKey"`
}

type LeaseResponse struct {
	Lease LeaseWire `json:"lease"`
}

type FinishRequest struct {
	Lease  LeaseWire `json:"lease"`
	Reason string    `json:"reason"`
}

type FinishResponse struct{}

type L2DecisionRequest struct {
	Call       CallContextWire `json:"call"`
	PoolID     string          `json:"poolId"`
	Meta       RequestMetaWire `json:"meta"`
	Candidates []CandidateWire `json:"candidates"`
}

type ScoreResponse struct {
	Scores []CandidateScoreWire `json:"scores"`
}

type CandidateScoreWire struct {
	CandidateID string  `json:"candidateId"`
	Score       float64 `json:"score"`
}

type PickResponse struct {
	CandidateID   string `json:"candidateId"`
	PlanType      string `json:"planType,omitempty"`
	PlanVersion   string `json:"planVersion,omitempty"`
	ExecutionPlan []byte `json:"executionPlan,omitempty"`
}

type PostScheduleRequest struct {
	Call                CallContextWire `json:"call"`
	PoolID              string          `json:"poolId"`
	CandidateID         string          `json:"candidateId"`
	CandidateGeneration string          `json:"candidateGeneration"`
	IdempotencyKey      string          `json:"idempotencyKey"`
}

type TransformRequest struct {
	Call        CallContextWire   `json:"call"`
	Headers     map[string]string `json:"headers,omitempty"`
	BoundedBody []byte            `json:"boundedBody,omitempty"`
}

type TransformResponse struct {
	Headers       map[string]string `json:"headers,omitempty"`
	BoundedBody   []byte            `json:"boundedBody,omitempty"`
	Rejected      bool              `json:"rejected"`
	RejectCode    string            `json:"rejectCode,omitempty"`
	RejectMessage string            `json:"rejectMessage,omitempty"`
}

type CollectSignalsRequest struct {
	BatchID   string          `json:"batchId,omitempty"`
	PoolID    string          `json:"poolId"`
	Endpoints []CandidateWire `json:"endpoints"`
	Cursor    string          `json:"cursor,omitempty"`
	Limit     int32           `json:"limit,omitempty"`
}

type SignalBatchWire struct {
	Signals []SignalWire `json:"signals"`
	Cursor  string       `json:"cursor,omitempty"`
}

type SignalWire struct {
	EndpointID      string  `json:"endpointId"`
	Generation      string  `json:"generation"`
	Name            string  `json:"name"`
	Value           float64 `json:"value"`
	Source          string  `json:"source"`
	SemanticVersion string  `json:"semanticVersion"`
	SampledUnixMs   int64   `json:"sampledUnixMs,omitempty"`
	ExpiresUnixMs   int64   `json:"expiresUnixMs,omitempty"`
}

type EventBatchWire struct {
	BatchID string      `json:"batchId,omitempty"`
	Events  []EventWire `json:"events"`
}

type EventWire struct {
	ID          string `json:"id"`
	RequestID   string `json:"requestId"`
	AttemptID   string `json:"attemptId"`
	Type        string `json:"type"`
	PayloadJSON []byte `json:"payloadJson,omitempty"`
}

type EventAckWire struct {
	Accepted int32 `json:"accepted"`
	Dropped  int32 `json:"dropped"`
}

func marshalJSON(v any) ([]byte, error) { return json.Marshal(v) }

func unmarshalJSON(data []byte, v any) error { return json.Unmarshal(data, v) }

func cloneStrMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}

func cloneIntMap(in map[string]int64) map[string]int64 {
	if in == nil {
		return nil
	}
	out := make(map[string]int64, len(in))
	maps.Copy(out, in)
	return out
}
