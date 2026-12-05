package plugin

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// FailurePolicy is the declared request-time behavior when a stage fails or
// exceeds its deadline. An empty value is fail-closed for compatibility with
// plans compiled before governance fields existed.
type FailurePolicy string

const (
	// FailurePolicyFailClosed never skips a stage.
	FailurePolicyFailClosed FailurePolicy = "fail_closed"
	// FailurePolicySkip permits degradation only for explicitly optional stages.
	FailurePolicySkip FailurePolicy = "skip"

	// MaxTimeoutMillis bounds every stage deadline. Hosts must reject larger
	// values during preparation instead of silently clamping them.
	MaxTimeoutMillis int64 = 30_000
)

// MountGovernance is projected from the plan Stage into a runtime mount.
type MountGovernance struct {
	FailurePolicy FailurePolicy `json:"failurePolicy,omitempty"`
	TimeoutMillis int64         `json:"timeoutMillis,omitempty"`
}

// StageProjection is the minimal, carrier-independent view a mount may use
// when deciding whether an invocation is authorized.
type StageProjection struct {
	MountID      string
	Stage        string
	PluginKey    string
	Category     Category
	Runtime      Runtime
	Permissions  []string
	Capabilities CapabilitySet
}

// OptionalStage reports whether a stage may degrade to a declared skip.
// Authentication, admission, hard filters and transport are never optional.
func OptionalStage(category Category, stage string) bool {
	switch category {
	case CategoryMetricsCollector:
		return stage == StageCollectSignals
	case CategoryObserver:
		return stage == StageConsumeEvents
	case CategoryL1:
		return stage == StageMatch
	case CategoryL2:
		return stage == StageScore || stage == StageFilter
	default:
		return false
	}
}

// ValidateGovernance rejects illegal policy/timeout combinations before a
// candidate plan becomes active. required means the declared mount is mandatory
// for the request path; optional degradation is only available when both the
// declaration and the stage category allow it.
func ValidateGovernance(manifest Manifest, stage string, required bool, gov MountGovernance) error {
	if !slices.Contains(manifest.Stages, stage) {
		return fmt.Errorf("plugin governance: %s does not declare stage %s", manifest.Key(), stage)
	}
	switch gov.FailurePolicy {
	case "", FailurePolicyFailClosed:
	case FailurePolicySkip:
		if required || !OptionalStage(manifest.Category, stage) {
			return fmt.Errorf("plugin governance: stage %s/%s cannot declare skip fallback", manifest.Category, stage)
		}
	default:
		return fmt.Errorf("plugin governance: unknown failure policy %q", gov.FailurePolicy)
	}
	if gov.TimeoutMillis < 0 || gov.TimeoutMillis > MaxTimeoutMillis {
		return fmt.Errorf("plugin governance: timeoutMillis %d outside [0,%d]", gov.TimeoutMillis, MaxTimeoutMillis)
	}
	return nil
}

// ProjectStage validates manifest, carrier, capability and permission claims
// for one stage. A projection never grants permissions not declared by the
// immutable plugin version.
func ProjectStage(manifest Manifest, stage string, host CapabilitySet, requiredPermissions []string) (StageProjection, error) {
	out := StageProjection{
		Stage:        stage,
		PluginKey:    manifest.Key(),
		Category:     manifest.Category,
		Runtime:      manifest.Runtime,
		Permissions:  append([]string(nil), manifest.Permissions...),
		Capabilities: cloneCapabilitySet(host),
	}
	if !slices.Contains(manifest.Stages, stage) {
		return StageProjection{}, fmt.Errorf("plugin projection: %s does not declare %s", out.PluginKey, stage)
	}
	if !CarrierSupportsStage(manifest.Runtime, manifest.Category, stage) {
		return StageProjection{}, fmt.Errorf("plugin projection: carrier %s does not support %s/%s",
			manifest.Runtime, manifest.Category, stage)
	}
	if _, err := manifest.CheckCapabilities(host); err != nil {
		return StageProjection{}, fmt.Errorf("plugin projection: %w", err)
	}
	for _, permission := range requiredPermissions {
		permission = strings.TrimSpace(permission)
		if permission == "" {
			return StageProjection{}, fmt.Errorf("plugin projection: empty required permission")
		}
		if !slices.Contains(manifest.Permissions, permission) {
			return StageProjection{}, fmt.Errorf("plugin projection: %s lacks permission %s", out.PluginKey, permission)
		}
	}
	return out, nil
}

// StageTimeout converts a validated governance timeout into a Go duration.
// Zero keeps the host default.
func (g MountGovernance) StageTimeout() time.Duration {
	return time.Duration(g.TimeoutMillis) * time.Millisecond
}

func cloneCapabilitySet(in CapabilitySet) CapabilitySet {
	if in == nil {
		return nil
	}
	out := make(CapabilitySet, len(in))
	maps.Copy(out, in)
	return out
}
