package plans

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// ValidatedExecution is the host-owned projection of an L2 Pick result. It
// contains no addresses or credentials; those stay in host transport wiring.
type ValidatedExecution struct {
	PlanType         string
	PlanVersion      string
	TargetID         string
	TargetGeneration string
	// Targets lists every authorized endpoint binding referenced by the plan
	// so the host can enforce revocation, address binding, and reservations
	// uniformly across single-endpoint and multi-step plans.
	Targets       []RoleBinding
	PrefillDecode *PrefillDecodeV1
	RawPlan       []byte
}

// ValidatePickExecution checks the plan type allow-list, version identity,
// candidate/generation binding and plan payload before a host may dispatch to
// an UpstreamExecutor. A Pick result is a single-attempt payload, never an
// arbitrary instruction stream.
func ValidatePickExecution(
	result plugin.PickResult,
	planVersion string,
	registry *Registry,
	granted GrantedPool,
	candidate plugin.Candidate,
) (ValidatedExecution, error) {
	if err := registry.Require(result.PlanType); err != nil {
		return ValidatedExecution{}, err
	}
	if candidate.ID == "" || candidate.Generation == "" {
		return ValidatedExecution{}, plugin.NewError(plugin.KindInvalidOutput, "missing_candidate_identity",
			"picked candidate must carry ID and generation")
	}
	if planVersion == "" {
		planVersion = result.PlanVersion
	}
	if planVersion != "" && planVersion != result.PlanType {
		return ValidatedExecution{}, plugin.NewError(plugin.KindInvalidOutput, "plan_version_mismatch",
			fmt.Sprintf("plan version %q does not identify %q", planVersion, result.PlanType))
	}
	if _, ok := granted.Endpoints[candidate.ID]; !ok {
		return ValidatedExecution{}, plugin.NewError(plugin.KindInvalidOutput, "endpoint_not_granted",
			fmt.Sprintf("candidate %q is outside granted pool %q", candidate.ID, granted.PoolID))
	}
	if got := granted.Endpoints[candidate.ID]; got != candidate.Generation {
		return ValidatedExecution{}, plugin.NewError(plugin.KindInvalidOutput, "generation_mismatch",
			fmt.Sprintf("candidate %q generation %q is not granted %q", candidate.ID, candidate.Generation, got))
	}
	if reg, ok := registry.Lookup(result.PlanType); ok && reg.Validate != nil {
		validated, err := reg.Validate(result.ExecutionPlan, planVersion, granted, candidate)
		if err != nil {
			return ValidatedExecution{}, err
		}
		if validated.PlanType == "" {
			validated.PlanType = result.PlanType
		}
		if validated.PlanVersion == "" {
			validated.PlanVersion = firstNonEmpty(planVersion, result.PlanType)
		}
		if validated.TargetID == "" {
			validated.TargetID = candidate.ID
			validated.TargetGeneration = candidate.Generation
		}
		if len(validated.Targets) == 0 {
			validated.Targets = []RoleBinding{{
				Role: "primary", EndpointID: validated.TargetID, Generation: validated.TargetGeneration,
			}}
		}
		for _, target := range validated.Targets {
			if err := requireGranted(granted, target); err != nil {
				return ValidatedExecution{}, err
			}
		}
		if len(validated.RawPlan) == 0 && len(result.ExecutionPlan) > 0 {
			validated.RawPlan = append([]byte(nil), result.ExecutionPlan...)
		}
		return validated, nil
	}
	switch result.PlanType {
	case PlanHTTPSingleEndpointV1:
		return validateSingleEndpoint(result.ExecutionPlan, candidate, planVersion)
	case PlanPrefillDecodeV1:
		plan, err := DecodePrefillDecodeV1(result.ExecutionPlan)
		if err != nil {
			return ValidatedExecution{}, err
		}
		if err := ValidatePrefillDecodeV1(plan, granted); err != nil {
			return ValidatedExecution{}, err
		}
		if err := registry.RequireEngine(result.PlanType, plan.Handoff.EngineProtocol); err != nil {
			return ValidatedExecution{}, err
		}
		return ValidatedExecution{
			PlanType: result.PlanType, PlanVersion: firstNonEmpty(planVersion, result.PlanType),
			TargetID: plan.Prefill.EndpointID, TargetGeneration: plan.Prefill.Generation,
			Targets:       []RoleBinding{plan.Prefill, plan.Decode},
			PrefillDecode: &plan,
			RawPlan:       append([]byte(nil), result.ExecutionPlan...),
		}, nil
	default:
		return ValidatedExecution{}, plugin.NewError(plugin.KindUnavailable, "unregistered_plan_type",
			fmt.Sprintf("plan type %q has no host validator", result.PlanType))
	}
}

type singleEndpointPlan struct {
	SchemaVersion string `json:"schemaVersion"`
	TargetID      string `json:"targetId"`
	Generation    string `json:"generation"`
}

func validateSingleEndpoint(raw []byte, candidate plugin.Candidate, version string) (ValidatedExecution, error) {
	out := ValidatedExecution{
		PlanType: PlanHTTPSingleEndpointV1, PlanVersion: firstNonEmpty(version, PlanHTTPSingleEndpointV1),
		TargetID: candidate.ID, TargetGeneration: candidate.Generation,
		Targets: []RoleBinding{{Role: "primary", EndpointID: candidate.ID, Generation: candidate.Generation}},
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return out, nil
	}
	var plan singleEndpointPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return ValidatedExecution{}, plugin.WrapError(plugin.KindInvalidOutput, "bad_plan_json", "invalid single-endpoint plan", err)
	}
	if plan.SchemaVersion != "" && plan.SchemaVersion != PlanHTTPSingleEndpointV1 {
		return ValidatedExecution{}, plugin.NewError(plugin.KindInvalidOutput, "unsupported_plan_version",
			fmt.Sprintf("schemaVersion %q is not %s", plan.SchemaVersion, PlanHTTPSingleEndpointV1))
	}
	if plan.TargetID != "" && plan.TargetID != candidate.ID {
		return ValidatedExecution{}, plugin.NewError(plugin.KindInvalidOutput, "target_mismatch",
			fmt.Sprintf("plan target %q does not match picked candidate %q", plan.TargetID, candidate.ID))
	}
	if plan.Generation != "" && plan.Generation != candidate.Generation {
		return ValidatedExecution{}, plugin.NewError(plugin.KindInvalidOutput, "generation_mismatch",
			fmt.Sprintf("plan generation %q does not match picked candidate %q", plan.Generation, candidate.Generation))
	}
	out.TargetID = firstNonEmpty(plan.TargetID, candidate.ID)
	out.TargetGeneration = firstNonEmpty(plan.Generation, candidate.Generation)
	out.Targets = []RoleBinding{{Role: "primary", EndpointID: out.TargetID, Generation: out.TargetGeneration}}
	out.RawPlan = append([]byte(nil), raw...)
	return out, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
