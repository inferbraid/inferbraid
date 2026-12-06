package release

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
)

const (
	unsupportedPlanVersion    = "unsupported_plan_version"
	unsupportedPlanCapability = "unsupported_plan_capability"
)

type planCompatibility struct {
	Version      string                         `json:"schemaVersion"`
	Requirements []planv1.CapabilityRequirement `json:"requiredCapabilities"`
}

func normalizePlanVersions(advertised []string) []string {
	// A repeated field cannot distinguish omitted from empty on every
	// carrier. An explicit nonempty list never falls back to plan/v1.
	if len(advertised) == 0 {
		return []string{planv1.SchemaVersion}
	}
	versions := make([]string, 0, len(advertised))
	for _, version := range advertised {
		if version != "" {
			versions = append(versions, version)
		}
	}
	slices.Sort(versions)
	return slices.Compact(versions)
}

func readPlanCompatibility(payload []byte) (planCompatibility, error) {
	if len(payload) == 0 {
		// Metadata-only releases predate plan delivery. They can participate
		// in the v1 coordinator flow but cannot supply plan bytes to a DP.
		return planCompatibility{Version: planv1.SchemaVersion}, nil
	}
	var header planCompatibility
	if err := json.Unmarshal(payload, &header); err != nil {
		return planCompatibility{}, fmt.Errorf("release: decode plan compatibility: %w", err)
	}
	if header.Version == "" {
		return planCompatibility{}, errors.New("release: plan schema version is required")
	}
	return header, nil
}

func (c *Coordinator) supportsPlanVersion(version string) bool {
	return version != "" && slices.Contains(c.supportedPlanVersions, version)
}

func (c *Coordinator) canUsePlan(member *MemberRecord, record *ReleaseRecord) bool {
	reason, _ := c.planIncompatibility(member, record)
	return reason == ""
}

func (c *Coordinator) planIncompatibility(member *MemberRecord, record *ReleaseRecord) (string, planv1.CapabilityRequirement) {
	if record == nil || !c.supportsPlanVersion(record.compatibility.Version) ||
		!slices.Contains(member.PlanVersions, record.compatibility.Version) {
		return unsupportedPlanVersion, planv1.CapabilityRequirement{}
	}
	for _, requirement := range record.compatibility.Requirements {
		if !slices.ContainsFunc(member.Capabilities, func(token string) bool {
			return capabilities.MatchToken(token, requirement)
		}) {
			return unsupportedPlanCapability, requirement
		}
	}
	return "", planv1.CapabilityRequirement{}
}
