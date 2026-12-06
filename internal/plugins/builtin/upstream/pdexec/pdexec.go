// Package pdexec implements the reference Prefill/Decode UpstreamExecutor.
//
// Compatibility: this executor only supports the mock-pd/v1 handoff dialect for
// verifiable dual-role mocks. It does not claim production vLLM, SGLang, or SMG
// engine compatibility; those require separate registered plan/engine versions.
package pdexec

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// SupportedPlanType is the PD plan this reference executor runs.
const SupportedPlanType = plans.PlanPrefillDecodeV1

// SupportedEngineProtocols lists handoff dialects accepted by this build.
var SupportedEngineProtocols = []string{plans.EngineMockPDV1}

// Reservation is one role-scoped attempt reservation owned by the host.
type Reservation struct {
	Role       string
	EndpointID string
	Generation string
	LeaseID    string
}

// StepRequest is one host-validated role send.
type StepRequest struct {
	Role         string
	EndpointID   string
	Generation   string
	AttemptID    string
	Headers      map[string]string
	Body         []byte
	HandoffToken string
	Handoff      plans.HandoffSpec
}

// StepResult is the transport outcome for one role.
type StepResult struct {
	SendEvidence plugin.SendEvidence
	StatusCode   int
	Headers      map[string]string
	Body         []byte
	HandoffToken string
	Usage        *meta.Usage
}

// MultiStepTransport is the host-controlled capability for PD plans. The plugin
// never dials, injects credentials, or invents endpoints outside the granted plan.
type MultiStepTransport interface {
	// Reserve acquires reservations for every role. On partial failure the host
	// must reverse-release already acquired handles before returning.
	Reserve(ctx context.Context, plan plans.PrefillDecodeV1) ([]Reservation, error)
	// ExecuteStep performs one role send via controlled transport.
	ExecuteStep(ctx context.Context, step StepRequest) (StepResult, error)
	// Release frees reservations in reverse acquisition order.
	Release(ctx context.Context, reservations []Reservation) error
}

// ValidatedInput is the host-expanded execute request after kernel plan
// validation (pool scope, generations, reachability, credentials).
type ValidatedInput struct {
	Plan      plans.PrefillDecodeV1
	Granted   plans.GrantedPool
	AttemptID string
	Headers   map[string]string
	Body      []byte
	// AuthoritativeUsage, when set by the host/protocol adapter, is the only
	// Token aggregate reported across roles.
	AuthoritativeUsage *meta.Usage
}

// Result extends ExecuteResult with per-role evidence and usage attribution.
type Result struct {
	plugin.ExecuteResult
	StepEvidence []plans.StepEvidence
	Usage        meta.Usage
	Reservations []Reservation
}

// Factory registers pdexec@builtin with an injected multi-step transport.
type Factory struct {
	Transport MultiStepTransport
	// PlanRegistry is optional; nil uses plans.DefaultRegistry for engine checks.
	PlanRegistry *plans.Registry
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "pdexec",
		Version:  "builtin",
		Category: plugin.CategoryUpstreamExecutor,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageExecute},
		Capabilities: []string{
			"plan:" + SupportedPlanType,
			"engine:" + plans.EngineMockPDV1,
		},
		ConfigSchema: `{"type":"object","properties":{},"additionalProperties":false}`,
		Labels: map[string]string{
			"inferbraid.com/reference-engine": plans.EngineMockPDV1,
			"inferbraid.com/production-claim": "none",
		},
	}
}

type instance struct {
	transport MultiStepTransport
	registry  *plans.Registry
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, _ []byte) (plugin.Instance, error) {
	if f.Transport == nil {
		return nil, plugin.NewError(
			plugin.KindUnavailable,
			"missing_host_transport",
			"pdexec requires a host-controlled multi-step transport",
		)
	}
	reg := f.PlanRegistry
	if reg == nil {
		reg = plans.DefaultRegistry()
	}
	return &instance{transport: f.Transport, registry: reg}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Execute implements plugin.UpstreamExecutor for SPI registration. PD execution
// requires a kernel-validated plan; callers must use ExecuteValidated. Plain
// Execute rejects so unvalidated multi-role sends cannot slip through.
func (i *instance) Execute(_ context.Context, in plugin.ExecuteInput) (plugin.ExecuteResult, error) {
	planType := strings.TrimSpace(in.PlanType)
	if planType != "" && planType != SupportedPlanType {
		return plugin.ExecuteResult{}, plugin.NewError(plugin.KindBusinessReject, "unsupported_plan_type",
			"pdexec only executes "+SupportedPlanType)
	}
	return plugin.ExecuteResult{}, plugin.NewError(plugin.KindBusinessReject, "validated_plan_required",
		"pdexec requires ExecuteValidated after kernel plan validation")
}

// ExecuteValidated runs Prefill then Decode with reservation cleanup.
func (i *instance) ExecuteValidated(ctx context.Context, in ValidatedInput) (Result, error) {
	if err := i.registry.Require(SupportedPlanType); err != nil {
		return Result{}, err
	}
	if err := plans.ValidatePrefillDecodeV1(in.Plan, in.Granted); err != nil {
		return Result{}, err
	}
	if err := i.registry.RequireEngine(SupportedPlanType, in.Plan.Handoff.EngineProtocol); err != nil {
		return Result{}, err
	}

	reservations, err := i.transport.Reserve(ctx, in.Plan)
	if err != nil {
		return Result{
			ExecuteResult: plugin.ExecuteResult{
				SendEvidence: plugin.SendEvidence{
					State:           plugin.SendStateNotSent,
					AllStepsNotSent: true,
				},
				SendState: plugin.SendStateNotSent,
			},
		}, err
	}

	out := Result{Reservations: reservations}
	var steps []plans.StepEvidence
	var perRoleUsage = map[string]meta.Usage{}
	released := false
	defer func() {
		if released {
			return
		}
		// Best-effort reverse-order cleanup on any exit path.
		_ = i.transport.Release(context.WithoutCancel(ctx), reverseReservations(reservations))
	}()

	prefillReq := StepRequest{
		Role:       plans.RolePrefill,
		EndpointID: in.Plan.Prefill.EndpointID,
		Generation: in.Plan.Prefill.Generation,
		AttemptID:  in.AttemptID,
		Headers:    cloneHeaders(in.Headers),
		Body:       append([]byte(nil), in.Body...),
		Handoff:    in.Plan.Handoff,
	}
	prefillRes, prefillErr := i.transport.ExecuteStep(ctx, prefillReq)
	steps = append(steps, plans.StepEvidence{Role: plans.RolePrefill, Evidence: normalizeStepEvidence(prefillRes.SendEvidence, plans.RolePrefill)})
	if prefillRes.Usage != nil {
		perRoleUsage[plans.RolePrefill] = *prefillRes.Usage
	}
	if prefillErr != nil || !successStatus(prefillRes.StatusCode) {
		out.StepEvidence = steps
		out.SendEvidence = plans.AggregateStepEvidence(steps)
		out.SendState = out.SendEvidence.State
		out.StatusCode = prefillRes.StatusCode
		out.Headers = prefillRes.Headers
		out.Body = prefillRes.Body
		out.Usage = plans.AggregateUsage(in.AuthoritativeUsage, perRoleUsage)
		if prefillErr == nil {
			prefillErr = plugin.NewError(plugin.KindBusinessReject, "prefill_failed",
				fmt.Sprintf("prefill status %d", prefillRes.StatusCode))
		}
		releaseErr := i.transport.Release(ctx, reverseReservations(reservations))
		released = true
		return out, joinErr(prefillErr, releaseErr)
	}
	if strings.TrimSpace(prefillRes.HandoffToken) == "" {
		steps[0].Evidence = preferUnknown(steps[0].Evidence)
		out.StepEvidence = steps
		out.SendEvidence = plans.AggregateStepEvidence(steps)
		out.SendState = out.SendEvidence.State
		out.Usage = plans.AggregateUsage(in.AuthoritativeUsage, perRoleUsage)
		err := plugin.NewError(plugin.KindInvalidOutput, "missing_handoff_token",
			"prefill succeeded without a handoff token; decode not started")
		releaseErr := i.transport.Release(ctx, reverseReservations(reservations))
		released = true
		return out, joinErr(err, releaseErr)
	}

	if err := ctx.Err(); err != nil {
		out.StepEvidence = steps
		out.SendEvidence = plans.AggregateStepEvidence(steps)
		out.SendState = out.SendEvidence.State
		out.Usage = plans.AggregateUsage(in.AuthoritativeUsage, perRoleUsage)
		releaseErr := i.transport.Release(ctx, reverseReservations(reservations))
		released = true
		return out, joinErr(err, releaseErr)
	}

	decodeReq := StepRequest{
		Role:         plans.RoleDecode,
		EndpointID:   in.Plan.Decode.EndpointID,
		Generation:   in.Plan.Decode.Generation,
		AttemptID:    in.AttemptID,
		Headers:      cloneHeaders(in.Headers),
		Body:         append([]byte(nil), in.Body...),
		HandoffToken: prefillRes.HandoffToken,
		Handoff:      in.Plan.Handoff,
	}
	decodeRes, decodeErr := i.transport.ExecuteStep(ctx, decodeReq)
	steps = append(steps, plans.StepEvidence{Role: plans.RoleDecode, Evidence: normalizeStepEvidence(decodeRes.SendEvidence, plans.RoleDecode)})
	if decodeRes.Usage != nil {
		perRoleUsage[plans.RoleDecode] = *decodeRes.Usage
	}

	out.StepEvidence = steps
	out.SendEvidence = plans.AggregateStepEvidence(steps)
	out.SendState = out.SendEvidence.State
	out.StatusCode = decodeRes.StatusCode
	out.Headers = decodeRes.Headers
	out.Body = decodeRes.Body
	out.Usage = plans.AggregateUsage(in.AuthoritativeUsage, perRoleUsage)

	releaseErr := i.transport.Release(ctx, reverseReservations(reservations))
	released = true
	if decodeErr != nil {
		return out, joinErr(decodeErr, releaseErr)
	}
	if !successStatus(decodeRes.StatusCode) {
		return out, joinErr(plugin.NewError(plugin.KindBusinessReject, "decode_failed",
			fmt.Sprintf("decode status %d", decodeRes.StatusCode)), releaseErr)
	}
	return out, releaseErr
}

func normalizeStepEvidence(ev plugin.SendEvidence, role string) plugin.SendEvidence {
	if ev.State == "" {
		ev.State = plugin.SendStateUnknown
	}
	if ev.LastStep == "" {
		ev.LastStep = role
	}
	if ev.State == plugin.SendStateNotSent && !ev.AllStepsNotSent {
		// Conservative: unknown write state cannot claim not_sent for the step.
		ev.State = plugin.SendStateUnknown
	}
	return ev
}

func preferUnknown(ev plugin.SendEvidence) plugin.SendEvidence {
	if ev.State == plugin.SendStateNotSent {
		ev.State = plugin.SendStateUnknown
		ev.AllStepsNotSent = false
	}
	return ev
}

func successStatus(code int) bool {
	return code >= 200 && code < 300
}

func reverseReservations(in []Reservation) []Reservation {
	out := make([]Reservation, len(in))
	for i := range in {
		out[len(in)-1-i] = in[i]
	}
	return out
}

func cloneHeaders(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}

func joinErr(a, b error) error {
	return errors.Join(a, b)
}

// WarmupRejectUnregistered is the DP warmup helper: missing plan registration
// fails preparation before traffic is admitted.
func WarmupRejectUnregistered(reg *plans.Registry, planType string) error {
	if reg == nil {
		reg = plans.DefaultRegistry()
	}
	return reg.Require(planType)
}

var (
	_ plugin.Factory          = Factory{}
	_ plugin.UpstreamExecutor = (*instance)(nil)
)
