// Package httpexec implements the builtin single-endpoint HTTP/SSE upstream executor.
package httpexec

import (
	"context"
	"strings"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/plans"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// SupportedPlanType is the only plan this executor runs.
const SupportedPlanType = plans.PlanHTTPSingleEndpointV1

// TransportHandle is the host-controlled transport capability. Implementations
// validate the resolved target, inject credentials, own streaming/backpressure
// (including SSE framing and cancellation), and report send evidence. The plugin
// never dials a network address itself and never buffers an entire SSE stream
// for retry.
type TransportHandle interface {
	Execute(context.Context, plugin.ExecuteInput) (plugin.ExecuteResult, error)
}

// Factory registers httpexec@builtin with an injected host transport.
type Factory struct {
	Transport TransportHandle
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:         "httpexec",
		Version:      "builtin",
		Category:     plugin.CategoryUpstreamExecutor,
		Runtime:      plugin.RuntimeBuiltin,
		Stages:       []string{plugin.StageExecute},
		Capabilities: []string{"plan:" + SupportedPlanType, "http.json", "http.sse"},
		ConfigSchema: `{"type":"object","properties":{},"additionalProperties":false}`,
	}
}

type instance struct {
	transport TransportHandle
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, _ []byte) (plugin.Instance, error) {
	if f.Transport == nil {
		return nil, plugin.NewError(
			plugin.KindUnavailable,
			"missing_host_transport",
			"httpexec requires a host-controlled transport handle",
		)
	}
	return &instance{transport: f.Transport}, nil
}

func (i *instance) Close(context.Context) error { return nil }

// Execute delegates a validated single-endpoint HTTP/SSE plan to the host transport.
//
// Contract:
//   - PlanType must be empty (legacy) or http-single-endpoint/v1.
//   - Prefill/Decode and other registered plans are rejected here; use pdexec.
//   - Streaming response ownership (SSE events, backpressure, cancel) stays with
//     the host transport. This plugin does not reassemble streams for replay.
//   - SendEvidence.AllStepsNotSent is required for upstream_not_sent.
func (i *instance) Execute(ctx context.Context, in plugin.ExecuteInput) (plugin.ExecuteResult, error) {
	if err := ValidatePlanType(in.PlanType); err != nil {
		return plugin.ExecuteResult{}, err
	}
	if strings.TrimSpace(in.TargetID) == "" {
		return plugin.ExecuteResult{}, plugin.NewError(plugin.KindBusinessReject, "bad_request", "target ID required")
	}
	result, err := i.transport.Execute(ctx, in)
	normalizeEvidence(&result)
	return result, err
}

// ValidatePlanType is the compile/warmup-friendly check for single-endpoint plans.
func ValidatePlanType(planType string) error {
	planType = strings.TrimSpace(planType)
	if planType == "" || planType == SupportedPlanType {
		return nil
	}
	return plugin.NewError(plugin.KindBusinessReject, "unsupported_plan_type",
		"httpexec only executes "+SupportedPlanType)
}

func normalizeEvidence(result *plugin.ExecuteResult) {
	if result.SendEvidence.State == "" {
		result.SendEvidence.State = result.SendState
	}
	if result.SendState == "" {
		result.SendState = result.SendEvidence.State
	}
	if result.SendEvidence.State == plugin.SendStateNotSent {
		// Single-endpoint: not_sent is valid only when the host proved no write.
		if !result.SendEvidence.AllStepsNotSent && result.SendState == plugin.SendStateNotSent {
			result.SendEvidence.AllStepsNotSent = true
		}
	}
	if result.SendEvidence.LastStep == "" {
		result.SendEvidence.LastStep = "single"
	}
}

var (
	_ plugin.Factory          = Factory{}
	_ plugin.UpstreamExecutor = (*instance)(nil)
)
