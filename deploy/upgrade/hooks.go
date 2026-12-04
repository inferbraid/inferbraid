// Package upgrade documents deploy-side hooks for planned InferBraid
// withdrawals and rolling upgrades (R-01). It does not talk to Kubernetes
// Gateway API or EPP.
package upgrade

import (
	"fmt"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
)

// WithdrawalHooks are the documented integration points for Admin and sync.
type WithdrawalHooks struct {
	// AfterHandoff is invoked when CP should IssueDrain to the current session.
	AfterHandoff func(cmd withdrawal.DrainCommand) error
	// AfterDraining removes the member from the planned release gate.
	AfterDraining func(releaseGroup, instanceID, sessionGeneration string) error
	// AfterInstanceDrained stops the process only after lossless/forced drain.
	AfterInstanceDrained func(op withdrawal.Operation) error
	// AfterIsolation clears Unknown without claiming lossless completion.
	AfterIsolation func(releaseGroup, instanceID string) error
}

// SchemaWindow is the expand → migrate → contract contract with a rollback deadline.
type SchemaWindow struct {
	Component     string
	ExpandFrom    string
	ExpandTo      string
	RollbackUntil time.Time
	Contracted    bool
}

// MayContract reports whether the schema may shrink.
func (w SchemaWindow) MayContract(now time.Time, serving []string) error {
	change := withdrawal.SchemaChange{
		Component:     w.Component,
		From:          w.ExpandTo,
		To:            w.ExpandTo + "-contracted",
		Phase:         withdrawal.SchemaContract,
		RollbackUntil: w.RollbackUntil,
	}
	return withdrawal.ValidateSchemaChange(change, serving, now)
}

// RollingPlan encodes host-first rolling order for CP/DP/Operator/plugin/Store.
type RollingPlan struct {
	Steps []withdrawal.RollingStep
}

// DefaultRollingPlan returns the documented host-first order.
func DefaultRollingPlan(compatibleRevision string, minRevocation uint64, minAdmission string) RollingPlan {
	targets := []string{
		withdrawal.TargetDataPlane,
		withdrawal.TargetControlPlane,
		withdrawal.TargetOperator,
		withdrawal.TargetPlugin,
		withdrawal.TargetStore,
	}
	steps := make([]withdrawal.RollingStep, 0, len(targets))
	for _, target := range targets {
		steps = append(steps, withdrawal.RollingStep{
			Target:                 target,
			HostFirst:              true,
			KeepOldRequests:        true,
			KeepOldLeases:          true,
			KeepOldVersions:        true,
			CompatibleRevision:     compatibleRevision,
			MinRevocationWatermark: minRevocation,
			MinAdmissionGeneration: minAdmission,
		})
	}
	return RollingPlan{Steps: steps}
}

// Validate checks every step against current watermarks.
func (p RollingPlan) Validate(currentRevocation uint64, currentAdmission string) error {
	if len(p.Steps) == 0 {
		return fmt.Errorf("upgrade: empty rolling plan")
	}
	for _, step := range p.Steps {
		if err := withdrawal.ValidateRollback(step, currentRevocation, currentAdmission); err != nil {
			return fmt.Errorf("upgrade: target %s: %w", step.Target, err)
		}
	}
	return nil
}
