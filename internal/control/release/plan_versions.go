package release

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

const unsupportedPlanVersion = "unsupported_plan_version"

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

func readPlanVersion(payload []byte) (string, error) {
	if len(payload) == 0 {
		// Metadata-only releases predate plan delivery. They can participate
		// in the v1 coordinator flow but cannot supply plan bytes to a DP.
		return planv1.SchemaVersion, nil
	}
	var header struct {
		SchemaVersion string `json:"schemaVersion"`
	}
	if err := json.Unmarshal(payload, &header); err != nil {
		return "", fmt.Errorf("release: decode plan schema version: %w", err)
	}
	if header.SchemaVersion == "" {
		return "", errors.New("release: plan schema version is required")
	}
	return header.SchemaVersion, nil
}

func (c *Coordinator) supportsPlanVersion(version string) bool {
	return version != "" && slices.Contains(c.supportedPlanVersions, version)
}

func (c *Coordinator) canUsePlan(member *MemberRecord, record *ReleaseRecord) bool {
	return record != nil && c.supportsPlanVersion(record.planVersion) &&
		slices.Contains(member.PlanVersions, record.planVersion)
}
