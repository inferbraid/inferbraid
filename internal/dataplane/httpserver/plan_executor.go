package httpserver

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/proxy"
	"github.com/inferbraid/inferbraid/internal/dataplane/transport"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// PlanExecutor executes a host-validated execution plan (for example, future
// prefill/decode or other multi-step engine plugins) using host-controlled
// transport and credentials. The host validates the plan type, engine dialect,
// authorized pool endpoints, generations, and revocations before invoking Execute.
type PlanExecutor interface {
	Execute(ctx context.Context, req PlanExecutionRequest) (proxy.Result, error)
}

// PlanExecutorFunc adapts a function to PlanExecutor.
type PlanExecutorFunc func(ctx context.Context, req PlanExecutionRequest) (proxy.Result, error)

// Execute invokes f.
func (f PlanExecutorFunc) Execute(ctx context.Context, req PlanExecutionRequest) (proxy.Result, error) {
	return f(ctx, req)
}

// PlanExecutionRequest carries the host-validated plan and transport controls
// for a single attempt. Executors must only dial endpoints in AuthorizedEndpoints
// through Client and must call Revalidate before sending each step.
type PlanExecutionRequest struct {
	RequestID           string
	AttemptID           string
	Attempt             int
	Entry               planv1.EntryMatch
	Route               planv1.AuthorizedRoute
	Pool                planv1.BackendPool
	Decision            pipeline.Decision
	Validated           plans.ValidatedExecution
	AuthorizedEndpoints map[string]planv1.StaticEndpoint
	Body                []byte
	Request             *http.Request
	ResponseWriter      http.ResponseWriter
	Client              *transport.HTTPClient
	Credential          *transport.Credential
	CallerAuthFields    []string
	Revalidate          func(endpointID, generation string) bool
	UsageSink           func(payload []byte, stream bool)
	FirstContentTimeout time.Duration
	StreamIdleTimeout   time.Duration
	TotalTimeout        time.Duration
	Replayable          bool
}

type planExecutorRegistry struct {
	mu    sync.RWMutex
	byKey map[string]PlanExecutor
}

func newPlanExecutorRegistry(initial map[string]PlanExecutor) *planExecutorRegistry {
	reg := &planExecutorRegistry{byKey: make(map[string]PlanExecutor, len(initial))}
	maps.Copy(reg.byKey, initial)
	return reg
}

func (r *planExecutorRegistry) register(planType string, exec PlanExecutor) error {
	planType = strings.TrimSpace(planType)
	if planType == "" {
		return fmt.Errorf("plan executor: planType is required")
	}
	if exec == nil {
		return fmt.Errorf("plan executor: executor for %q is nil", planType)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byKey[planType]; exists {
		return fmt.Errorf("plan executor: %q already registered", planType)
	}
	r.byKey[planType] = exec
	return nil
}

func (r *planExecutorRegistry) lookup(planType string) (PlanExecutor, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	exec, ok := r.byKey[planType]
	return exec, ok
}

// RegisterPlanExecutor attaches a host-side executor for a registered plan type
// so future multi-step or disaggregated engine plugins can plug into the live
// gateway without modifying the core HTTP request handler.
func (s *Server) RegisterPlanExecutor(planType string, exec PlanExecutor) error {
	if s.planExecutors == nil {
		s.planExecutors = newPlanExecutorRegistry(nil)
	}
	return s.planExecutors.register(planType, exec)
}

func grantedPoolForDecision(decision pipeline.Decision) (granted plans.GrantedPool, endpoints map[string]planv1.StaticEndpoint) {
	source := decision.AuthorizedEndpoints
	if len(source) == 0 {
		source = decision.Pool.StaticEndpoints
	}
	endpoints = make(map[string]planv1.StaticEndpoint, len(source)+1)
	generations := make(map[string]string, len(source)+1)
	for _, ep := range source {
		if !ep.Selectable || ep.ID == "" {
			continue
		}
		endpoints[ep.ID] = ep
		generations[ep.ID] = ep.Generation
	}
	if decision.Endpoint.ID != "" {
		if _, ok := endpoints[decision.Endpoint.ID]; !ok && decision.Endpoint.Selectable {
			endpoints[decision.Endpoint.ID] = decision.Endpoint
			generations[decision.Endpoint.ID] = decision.Endpoint.Generation
		}
	}
	granted = plans.GrantedPool{
		PoolID:    decision.Pool.ID,
		Endpoints: generations,
	}
	return granted, endpoints
}

func (s *Server) validateDecisionPlan(decision pipeline.Decision) (
	validated plans.ValidatedExecution,
	authorized map[string]planv1.StaticEndpoint,
	executor PlanExecutor,
	errCode string,
	errReason string,
) {
	if decision.PlanType == "" {
		return plans.ValidatedExecution{}, nil, nil, "", ""
	}
	if err := s.PlanRegistry.Require(decision.PlanType); err != nil {
		return plans.ValidatedExecution{}, nil, nil, "unregistered_plan_type", err.Error()
	}
	granted, authorized := grantedPoolForDecision(decision)
	validated, err := plans.ValidatePickExecution(
		plugin.PickResult{
			CandidateID:   decision.Endpoint.ID,
			PlanType:      decision.PlanType,
			PlanVersion:   decision.PlanVersion,
			ExecutionPlan: decision.ExecutionPlan,
		},
		decision.PlanVersion,
		s.PlanRegistry,
		granted,
		plugin.Candidate{ID: decision.Endpoint.ID, Generation: decision.Endpoint.Generation},
	)
	if err != nil {
		return plans.ValidatedExecution{}, nil, nil, "invalid_execution_plan", err.Error()
	}
	if exec, ok := s.planExecutors.lookup(validated.PlanType); ok {
		return validated, authorized, exec, "", ""
	}
	if validated.PlanType == plans.PlanHTTPSingleEndpointV1 {
		return validated, authorized, nil, "", ""
	}
	return validated, authorized, nil, "plan_executor_unconfigured",
		fmt.Sprintf("execution plan %q is validated but no host PlanExecutor is registered", validated.PlanType)
}
