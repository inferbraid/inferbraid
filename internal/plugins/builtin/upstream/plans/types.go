// Package plans defines versioned upstream execution-plan types, compile-time
// registration, multi-step send evidence, and usage aggregation rules used by
// builtin UpstreamExecutor plugins.
package plans

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Registered plan type identifiers. New types require an explicit registry entry
// and a compatible executor; unknown types are rejected at compile or warmup.
const (
	PlanHTTPSingleEndpointV1 = "http-single-endpoint/v1"
	PlanPrefillDecodeV1      = "prefill-decode/v1"
)

// Role names for Prefill/Decode plans.
const (
	RolePrefill = "prefill"
	RoleDecode  = "decode"
)

// EngineMockPDV1 is the only handoff dialect exercised by the reference PD
// executor. It is a test/reference protocol and does not claim production
// vLLM/SGLang/SMG compatibility.
const EngineMockPDV1 = "mock-pd/v1"

// RoleBinding identifies one role inside a granted pool.
type RoleBinding struct {
	Role       string `json:"role"`
	EndpointID string `json:"endpointId"`
	Generation string `json:"generation"`
}

// HandoffSpec carries versioned engine-specific handoff metadata. Credentials
// and dial addresses are never embedded; the kernel binds those after validation.
type HandoffSpec struct {
	EngineProtocol string            `json:"engineProtocol"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

// PrefillDecodeV1 is the versioned Prefill/Decode handoff plan.
type PrefillDecodeV1 struct {
	SchemaVersion string      `json:"schemaVersion"`
	PoolID        string      `json:"poolId"`
	Prefill       RoleBinding `json:"prefill"`
	Decode        RoleBinding `json:"decode"`
	Handoff       HandoffSpec `json:"handoff"`
}

// GrantedPool is the kernel-authorized endpoint set for one pool.
type GrantedPool struct {
	PoolID    string
	Endpoints map[string]string // endpointID -> required generation
}

// StepEvidence records one role step's transport outcome.
type StepEvidence struct {
	Role     string
	Evidence plugin.SendEvidence
}

// DecodePrefillDecodeV1 parses and structurally validates plan bytes.
func DecodePrefillDecodeV1(raw []byte) (PrefillDecodeV1, error) {
	if len(raw) == 0 {
		return PrefillDecodeV1{}, plugin.NewError(plugin.KindInvalidOutput, "empty_plan", "prefill-decode plan bytes required")
	}
	var plan PrefillDecodeV1
	if err := json.Unmarshal(raw, &plan); err != nil {
		return PrefillDecodeV1{}, plugin.WrapError(plugin.KindInvalidOutput, "bad_plan_json", "invalid prefill-decode plan", err)
	}
	if err := validatePrefillDecodeStructure(plan); err != nil {
		return PrefillDecodeV1{}, err
	}
	return plan, nil
}

// MarshalPrefillDecodeV1 encodes a validated plan.
func MarshalPrefillDecodeV1(plan PrefillDecodeV1) ([]byte, error) {
	if err := validatePrefillDecodeStructure(plan); err != nil {
		return nil, err
	}
	return json.Marshal(plan)
}

// ValidatePrefillDecodeV1 checks structure plus granted-pool identity/generation.
func ValidatePrefillDecodeV1(plan PrefillDecodeV1, granted GrantedPool) error {
	if err := validatePrefillDecodeStructure(plan); err != nil {
		return err
	}
	if strings.TrimSpace(granted.PoolID) == "" {
		return plugin.NewError(plugin.KindInvalidOutput, "missing_granted_pool", "granted pool ID required")
	}
	if plan.PoolID != granted.PoolID {
		return plugin.NewError(plugin.KindInvalidOutput, "pool_mismatch",
			fmt.Sprintf("plan pool %q is outside granted pool %q", plan.PoolID, granted.PoolID))
	}
	if err := requireGranted(granted, plan.Prefill); err != nil {
		return err
	}
	return requireGranted(granted, plan.Decode)
}

func validatePrefillDecodeStructure(plan PrefillDecodeV1) error {
	if plan.SchemaVersion != PlanPrefillDecodeV1 {
		return plugin.NewError(plugin.KindInvalidOutput, "unsupported_plan_version",
			fmt.Sprintf("schemaVersion %q is not %s", plan.SchemaVersion, PlanPrefillDecodeV1))
	}
	if strings.TrimSpace(plan.PoolID) == "" {
		return plugin.NewError(plugin.KindInvalidOutput, "missing_pool", "poolId required")
	}
	if err := validateRole(plan.Prefill, RolePrefill); err != nil {
		return err
	}
	if err := validateRole(plan.Decode, RoleDecode); err != nil {
		return err
	}
	if plan.Prefill.EndpointID == plan.Decode.EndpointID {
		return plugin.NewError(plugin.KindInvalidOutput, "role_collision",
			"prefill and decode must bind distinct endpoints")
	}
	if strings.TrimSpace(plan.Handoff.EngineProtocol) == "" {
		return plugin.NewError(plugin.KindInvalidOutput, "missing_handoff_protocol", "handoff.engineProtocol required")
	}
	return nil
}

func validateRole(role RoleBinding, want string) error {
	if role.Role != want {
		return plugin.NewError(plugin.KindInvalidOutput, "bad_role",
			fmt.Sprintf("role %q must be %q", role.Role, want))
	}
	if strings.TrimSpace(role.EndpointID) == "" || strings.TrimSpace(role.Generation) == "" {
		return plugin.NewError(plugin.KindInvalidOutput, "incomplete_role",
			fmt.Sprintf("%s requires endpointId and generation", want))
	}
	return nil
}

func requireGranted(granted GrantedPool, role RoleBinding) error {
	gen, ok := granted.Endpoints[role.EndpointID]
	if !ok {
		return plugin.NewError(plugin.KindInvalidOutput, "endpoint_not_granted",
			fmt.Sprintf("%s endpoint %q is outside granted pool %q", role.Role, role.EndpointID, granted.PoolID))
	}
	if gen != role.Generation {
		return plugin.NewError(plugin.KindInvalidOutput, "generation_mismatch",
			fmt.Sprintf("%s endpoint %q generation %q does not match granted %q",
				role.Role, role.EndpointID, role.Generation, gen))
	}
	return nil
}

// AggregateStepEvidence merges per-step send evidence. Overall not_sent is
// reported only when every step is proven not_sent; any sent or unknown step
// prevents not_sent (including partial PD failure after prefill may have run).
func AggregateStepEvidence(steps []StepEvidence) plugin.SendEvidence {
	if len(steps) == 0 {
		return plugin.SendEvidence{
			State:           plugin.SendStateNotSent,
			AllStepsNotSent: true,
		}
	}
	allNotSent := true
	var last string
	var bytesWritten int64
	var hasBytes bool
	sawSent := false
	sawUnknown := false
	for _, step := range steps {
		ev := step.Evidence
		if ev.State == "" {
			ev.State = plugin.SendStateUnknown
		}
		if !ev.AllStepsNotSent || ev.State != plugin.SendStateNotSent {
			allNotSent = false
		}
		switch ev.State {
		case plugin.SendStateSent:
			sawSent = true
		case plugin.SendStateUnknown:
			sawUnknown = true
		case plugin.SendStateNotSent:
			// keep
		default:
			sawUnknown = true
			allNotSent = false
		}
		if step.Role != "" {
			last = step.Role
		} else if ev.LastStep != "" {
			last = ev.LastStep
		}
		if ev.BytesWritten != nil {
			hasBytes = true
			bytesWritten += *ev.BytesWritten
		}
	}
	out := plugin.SendEvidence{
		AllStepsNotSent: allNotSent,
		LastStep:        last,
	}
	if hasBytes {
		out.BytesWritten = &bytesWritten
	}
	switch {
	case allNotSent:
		out.State = plugin.SendStateNotSent
	case sawUnknown && !sawSent:
		out.State = plugin.SendStateUnknown
	case sawSent:
		out.State = plugin.SendStateSent
	default:
		out.State = plugin.SendStateUnknown
	}
	return out
}

// AggregateUsage returns an authoritative aggregate when provided; otherwise it
// marks usage missing and never sums Token counts across Prefill/Decode roles.
func AggregateUsage(authoritative *meta.Usage, _ map[string]meta.Usage) meta.Usage {
	if authoritative != nil {
		out := *authoritative
		if out.Availability == "" {
			out.Availability = meta.UsageReported
		}
		return out
	}
	return meta.Usage{Availability: meta.UsageMissing}
}
