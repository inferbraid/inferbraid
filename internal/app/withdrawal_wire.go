package app

import (
	"context"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// withdrawalBridge adapts the release coordinator to withdrawal package hooks.
type withdrawalBridge struct {
	coordinator *release.Coordinator
}

func newWithdrawalService(st store.Store, coordinator *release.Coordinator) *withdrawal.Service {
	svc := withdrawal.New(st)
	bridge := &withdrawalBridge{coordinator: coordinator}
	svc.SetGateClearer(bridge)
	return svc
}

func pendingDrain(ctx context.Context, svc *withdrawal.Service, snapshot release.Snapshot, instanceID, generation string) (*syncv1.Drain, error) {
	member, ok := snapshot.Members[instanceID]
	if !ok || generation == "" || member.SessionGeneration != generation {
		return nil, nil
	}
	cmd, err := svc.PendingDrain(ctx, snapshot.ReleaseGroup, instanceID, member.AdmissionGeneration)
	if err != nil || cmd == nil {
		return nil, err
	}
	return &syncv1.Drain{
		WithdrawalID: cmd.WithdrawalID, InstanceID: instanceID,
		AdmissionGeneration: member.AdmissionGeneration, SessionGeneration: generation,
	}, nil
}

func recordRuntimeDrain(
	ctx context.Context,
	svc *withdrawal.Service,
	coordinator *release.Coordinator,
	instance, generation string,
	message syncv1.ControlMessage,
) error {
	if svc == nil {
		return nil
	}
	report := withdrawal.DrainReport{InstanceID: instance, Draining: true}
	if message.Draining != nil {
		report.WithdrawalID = message.Draining.WithdrawalID
		report.SessionGeneration = message.Draining.SessionGeneration
	} else if message.InstanceDrained != nil {
		report.WithdrawalID = message.InstanceDrained.WithdrawalID
		report.SessionGeneration = message.InstanceDrained.SessionGeneration
		report.InstanceDrained = true
	}
	if report.WithdrawalID == "" || generation == "" || report.SessionGeneration != generation {
		return nil
	}
	return coordinator.RecordWithdrawalDrain(ctx, instance, generation, report.InstanceDrained,
		func(tx store.Txn, admission string) (bool, error) {
			return svc.RecordCurrentDrainReport(ctx, tx, coordinator.ReleaseGroup, admission, report)
		})
}

func requestRuntimeAdmission(
	ctx context.Context,
	svc *withdrawal.Service,
	coordinator *release.Coordinator,
	instance, generation string,
	request syncv1.RequestAdmission,
) ([]syncv1.ControlMessage, error) {
	if generation == "" || request.SessionGeneration != generation {
		return []syncv1.ControlMessage{{Nack: &syncv1.Nack{Stage: "admission", Reason: "stale_session"}}}, nil
	}
	grant, rejected, err := coordinator.HandleGuardedAdmission(ctx, instance, request,
		func(tx store.Txn, admission string) (bool, error) {
			return svc.BlocksAdmission(ctx, tx, coordinator.ReleaseGroup, instance, admission)
		})
	if err != nil {
		return nil, err
	}
	if rejected != nil {
		return []syncv1.ControlMessage{{Nack: rejected}}, nil
	}
	if grant != nil {
		return []syncv1.ControlMessage{{AdmissionGranted: grant}}, nil
	}
	return nil, nil
}

func (b *withdrawalBridge) ClearUnknownBlock(group, instanceID, admissionGeneration string) error {
	if b.coordinator == nil {
		return nil
	}
	if b.coordinator.ReleaseGroup != group {
		return nil
	}
	return b.coordinator.ClearUnknownBlockForAdmission(context.Background(), instanceID, admissionGeneration)
}

func (b *withdrawalBridge) MarkMemberDraining(_, instanceID, sessionGeneration string) error {
	if b.coordinator == nil {
		return nil
	}
	return b.coordinator.MarkMemberDraining(context.Background(), instanceID, sessionGeneration)
}

func (b *withdrawalBridge) RemoveDrainedMember(_, instanceID string) error {
	if b.coordinator == nil {
		return nil
	}
	return b.coordinator.RemoveDrainedMember(context.Background(), instanceID)
}
