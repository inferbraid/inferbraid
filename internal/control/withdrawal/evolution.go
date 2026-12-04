package withdrawal

import (
	"fmt"
	"slices"
	"time"
)

// SchemaPhase describes Store / plugin schema evolution within a rollback window.
const (
	SchemaExpand   = "expand"
	SchemaMigrate  = "migrate"
	SchemaContract = "contract"
)

// SchemaChange records one forward-compatible schema step.
type SchemaChange struct {
	Component string // store | plugin | crd | sync
	From      string
	To        string
	Phase     string
	// ReadableBy lists binary/schema versions that can still read the result.
	ReadableBy []string
	// WritableBy lists versions that can still write during the window.
	WritableBy    []string
	RollbackUntil time.Time
}

// RollingTarget identifies a rolling upgrade subject.
const (
	TargetControlPlane = "control-plane"
	TargetDataPlane    = "data-plane"
	TargetOperator     = "operator"
	TargetPlugin       = "plugin-service"
	TargetStore        = "store"
)

// RollingStep is one ordered host-then-capability action.
type RollingStep struct {
	Target          string
	HostFirst       bool
	KeepOldRequests bool
	KeepOldLeases   bool
	KeepOldVersions bool
	// CompatibleRevision is the rollback target; revocation/generation
	// watermarks must not decrease when converging to it.
	CompatibleRevision     string
	MinRevocationWatermark uint64
	MinAdmissionGeneration string
}

// ValidateSchemaChange rejects contract steps that would break still-serving
// or still-supported rollback readers.
func ValidateSchemaChange(change SchemaChange, servingVersions []string, now time.Time) error {
	if change.From == "" || change.To == "" {
		return fmt.Errorf("%w: schema versions required", ErrInvalid)
	}
	switch change.Phase {
	case SchemaExpand, SchemaMigrate:
		for _, version := range servingVersions {
			if !contains(change.ReadableBy, version) {
				return fmt.Errorf("%w: serving version %q cannot read expanded schema", ErrConflict, version)
			}
		}
	case SchemaContract:
		if !change.RollbackUntil.IsZero() && now.Before(change.RollbackUntil) {
			return fmt.Errorf("%w: contract blocked until rollback window ends", ErrConflict)
		}
		for _, version := range servingVersions {
			if contains(change.ReadableBy, version) || contains(change.WritableBy, version) {
				return fmt.Errorf("%w: serving version %q still needs contracted schema", ErrConflict, version)
			}
		}
	default:
		return fmt.Errorf("%w: unknown schema phase %q", ErrInvalid, change.Phase)
	}
	return nil
}

// ValidateRollback ensures rollback converges to a compatible revision without
// lowering revocation or admission watermarks.
func ValidateRollback(step RollingStep, currentRevocation uint64, currentAdmission string) error {
	if step.CompatibleRevision == "" {
		return fmt.Errorf("%w: compatible revision required", ErrInvalid)
	}
	if currentRevocation < step.MinRevocationWatermark {
		return fmt.Errorf("%w: revocation watermark would decrease", ErrConflict)
	}
	if step.MinAdmissionGeneration != "" &&
		currentAdmission != "" &&
		compareGeneration(currentAdmission, step.MinAdmissionGeneration) < 0 {
		return fmt.Errorf("%w: admission generation would decrease", ErrConflict)
	}
	if !step.HostFirst {
		return fmt.Errorf("%w: host must roll before enabling new capabilities", ErrInvalid)
	}
	return nil
}

// PluginRetention decides whether an old plugin instance may be reclaimed.
type PluginRetention struct {
	Version           string
	SameVersionLeases int
	InFlightRequests  int
	Drained           bool
}

// MayReclaimPlugin reports whether an old plugin instance may stop.
func MayReclaimPlugin(r PluginRetention) bool {
	return r.SameVersionLeases == 0 && r.InFlightRequests == 0 && r.Drained
}

func contains(list []string, item string) bool {
	return slices.Contains(list, item)
}

func compareGeneration(a, b string) int {
	var left, right int
	_, _ = fmt.Sscanf(a, "%d", &left)
	_, _ = fmt.Sscanf(b, "%d", &right)
	switch {
	case left < right:
		return -1
	case left > right:
		return 1
	default:
		if a == b {
			return 0
		}
		if a < b {
			return -1
		}
		return 1
	}
}
