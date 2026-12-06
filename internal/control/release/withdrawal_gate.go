package release

import (
	"context"
	"errors"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// RecordWithdrawalDrain serializes a report with replacement sessions,
// admission changes, and release commits. write must update the matching
// withdrawal in the same transaction before the member can leave the gate.
func (c *Coordinator) RecordWithdrawalDrain(
	ctx context.Context,
	instanceID, sessionGeneration string,
	complete bool,
	write func(store.Txn, string) (bool, error),
) error {
	if c.Store == nil || sessionGeneration == "" {
		return nil
	}
	var dispatchIDs []string
	err := c.mutate(ctx, func(state *groupState, tx store.Txn) error {
		member := state.Members[instanceID]
		if member == nil || member.SessionGeneration != sessionGeneration || member.AdmissionGeneration == "" {
			return errNoDrainUpdate
		}
		updated, err := write(tx, member.AdmissionGeneration)
		if err != nil {
			return err
		}
		if !updated {
			return errNoDrainUpdate
		}
		member.State = MemberDraining
		if complete {
			delete(state.Members, instanceID)
			for revision, refs := range state.PlanReferences {
				delete(refs, "member:"+instanceID)
				if len(refs) == 0 {
					delete(state.PlanReferences, revision)
				}
			}
		}
		now := time.Now().UTC()
		if warming := state.Releases[state.WarmingReleaseID]; warming != nil {
			delete(warming.Gate, instanceID)
			delete(warming.PreparedACKs, instanceID)
			if allGatePreparedLocked(state, warming) && c.commitLocked(state, warming, now) == nil {
				dispatchIDs = currentMemberIDs(state)
			}
		}
		updateConvergenceLocked(state, now)
		return nil
	})
	if errors.Is(err, errNoDrainUpdate) {
		return nil
	}
	if err == nil {
		c.dispatch(dispatchIDs)
	}
	return err
}

var errNoDrainUpdate = errors.New("release: no current withdrawal update")

// IssueDrain dispatches a Drain command on the current control session path.
func (c *Coordinator) IssueDrain(
	withdrawalID, instanceID, admissionGeneration, sessionGeneration string,
) error {
	if c == nil || instanceID == "" || withdrawalID == "" {
		return nil
	}
	c.mu.Lock()
	dispatch := c.dispatcher
	c.mu.Unlock()
	if dispatch == nil {
		return nil
	}
	dispatch(instanceID, []syncv1.ControlMessage{{
		Drain: &syncv1.Drain{
			WithdrawalID:        withdrawalID,
			InstanceID:          instanceID,
			AdmissionGeneration: admissionGeneration,
			SessionGeneration:   sessionGeneration,
		},
	}})
	return nil
}

// ClearUnknownBlock lifts a lost-session Unknown mark after isolated or
// termination proof. It does not claim lossless drain completion.
func (c *Coordinator) ClearUnknownBlock(ctx context.Context, instanceID string) error {
	if instanceID == "" {
		return nil
	}
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		return clearUnknownLocked(state, instanceID)
	})
}

// ClearUnknownBlockForAdmission applies trusted isolation only to the
// admission generation named by the withdrawal.
func (c *Coordinator) ClearUnknownBlockForAdmission(ctx context.Context, instanceID, admissionGeneration string) error {
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		if member := state.Members[instanceID]; member != nil && member.AdmissionGeneration == admissionGeneration {
			return clearUnknownLocked(state, instanceID)
		}
		return nil
	})
}

// MarkMemberDraining records that the instance stopped admitting new requests
// and may leave the planned release gate.
func (c *Coordinator) MarkMemberDraining(ctx context.Context, instanceID, sessionGeneration string) error {
	if instanceID == "" {
		return nil
	}
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		member := state.Members[instanceID]
		if member == nil {
			return nil
		}
		if sessionGeneration != "" && member.SessionGeneration != sessionGeneration {
			return nil
		}
		member.State = MemberDraining
		if warming := state.Releases[state.WarmingReleaseID]; warming != nil {
			delete(warming.Gate, instanceID)
			delete(warming.PreparedACKs, instanceID)
		}
		return nil
	})
}

// RemoveDrainedMember drops a fully drained instance from the member registry.
func (c *Coordinator) RemoveDrainedMember(ctx context.Context, instanceID string) error {
	if instanceID == "" {
		return nil
	}
	return c.mutate(ctx, func(state *groupState, _ store.Txn) error {
		delete(state.Members, instanceID)
		if warming := state.Releases[state.WarmingReleaseID]; warming != nil {
			delete(warming.Gate, instanceID)
			delete(warming.PreparedACKs, instanceID)
		}
		return nil
	})
}

func clearUnknownLocked(state *groupState, instanceID string) error {
	member := state.Members[instanceID]
	if member == nil {
		return nil
	}
	if member.State == MemberUnknown {
		member.State = MemberPending
		member.AdmissionGeneration = ""
		member.AdmissionRevision = ""
	}
	return nil
}
