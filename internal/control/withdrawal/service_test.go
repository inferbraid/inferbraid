package withdrawal_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/control/withdrawal"
)

type fakeDispatcher struct {
	cmds []withdrawal.DrainCommand
	err  error
}

func (f *fakeDispatcher) IssueDrain(cmd withdrawal.DrainCommand) error {
	f.cmds = append(f.cmds, cmd)
	return f.err
}

type fakeGate struct {
	cleared  []string
	draining []string
	removed  []string
}

func (f *fakeGate) ClearUnknownBlock(_, instanceID, _ string) error {
	f.cleared = append(f.cleared, instanceID)
	return nil
}

func (f *fakeGate) MarkMemberDraining(_, instanceID, _ string) error {
	f.draining = append(f.draining, instanceID)
	return nil
}

func (f *fakeGate) RemoveDrainedMember(_, instanceID string) error {
	f.removed = append(f.removed, instanceID)
	return nil
}

func TestHandoffIssuesDrainAndLosslessOnlyWithoutForceCancel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, dispatcher, gate := newService(t)

	op, err := svc.Create(ctx, withdrawal.CreateRequest{
		ID: "w-1", ReleaseGroup: "rg", InstanceID: "dp-1",
		AdmissionGeneration: "10", SessionGeneration: "s1",
		IngressCoverage: []string{"l7-a", "l7-b"}, CoverageVersion: "cov-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if op.State != withdrawal.StatePending {
		t.Fatalf("state = %s", op.State)
	}

	op, err = svc.ConfirmIngress(ctx, "w-1", withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceHandoff, CoverageVersion: "cov-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dispatcher.cmds) != 1 || dispatcher.cmds[0].WithdrawalID != "w-1" {
		t.Fatalf("drain commands = %+v", dispatcher.cmds)
	}
	if op.State != withdrawal.StateDrainIssued {
		t.Fatalf("state after handoff = %s", op.State)
	}

	op, err = svc.RecordDrainReport(ctx, withdrawal.DrainReport{
		WithdrawalID: "w-1", InstanceID: "dp-1", SessionGeneration: "s1",
		AdmissionGeneration: "10", Draining: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !op.DataPlaneDraining || len(gate.draining) != 1 {
		t.Fatalf("draining not recorded: %+v gate=%+v", op, gate)
	}

	op, err = svc.RecordDrainReport(ctx, withdrawal.DrainReport{
		WithdrawalID: "w-1", InstanceID: "dp-1", InstanceDrained: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !op.LosslessComplete || !op.InstanceDrained {
		t.Fatalf("expected lossless drained: %+v", op)
	}
}

func TestIsolatedAndTerminationAreNotLossless(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, dispatcher, gate := newService(t)

	_, err := svc.Create(ctx, withdrawal.CreateRequest{
		ID: "w-iso", ReleaseGroup: "rg", InstanceID: "dp-2",
		AdmissionGeneration: "11", SessionGeneration: "s2",
		IngressCoverage: []string{"l7-a"}, CoverageVersion: "cov-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	op, err := svc.ConfirmIngress(ctx, "w-iso", withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceIsolated, CoverageVersion: "cov-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if op.LosslessComplete || !op.ClearsUnknownBlock || len(dispatcher.cmds) != 0 {
		t.Fatalf("isolated must clear block without drain/lossless: %+v cmds=%+v", op, dispatcher.cmds)
	}
	if len(gate.cleared) != 1 {
		t.Fatalf("gate cleared = %v", gate.cleared)
	}

	_, err = svc.Create(ctx, withdrawal.CreateRequest{
		ID: "w-term", ReleaseGroup: "rg", InstanceID: "dp-3",
		AdmissionGeneration: "12", SessionGeneration: "s3",
		IngressCoverage: []string{"l7-a"}, CoverageVersion: "cov-3",
	})
	if err != nil {
		t.Fatal(err)
	}
	op, err = svc.ConfirmTermination(ctx, "w-term", withdrawal.TerminationConfirmation{
		Evidence: withdrawal.EvidenceTerminated,
	})
	if err != nil {
		t.Fatal(err)
	}
	if op.LosslessComplete || op.State != withdrawal.StateTerminated {
		t.Fatalf("termination must not be lossless: %+v", op)
	}
}

func TestIncompleteCoveragePausesReplace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := newService(t)
	_, err := svc.Create(ctx, withdrawal.CreateRequest{
		ID: "w-pause", ReleaseGroup: "rg", InstanceID: "dp-4",
		AdmissionGeneration: "13", SessionGeneration: "s4",
		IngressCoverage: []string{"l7-a"}, CoverageVersion: "cov-4",
	})
	if err != nil {
		t.Fatal(err)
	}
	op, err := svc.ConfirmIngress(ctx, "w-pause", withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceHandoff, CoverageVersion: "cov-4",
		IncompleteCoverage: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if op.State != withdrawal.StatePaused {
		t.Fatalf("state = %s", op.State)
	}
	if err := svc.MayReplace(op); err == nil {
		t.Fatal("expected pause error")
	}
}

func TestIdempotentCreateAndSingleActiveAdmission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := newService(t)
	req := withdrawal.CreateRequest{
		ID: "w-idem", ReleaseGroup: "rg", InstanceID: "dp-5",
		AdmissionGeneration: "14", SessionGeneration: "s5",
		IngressCoverage: []string{"l7-a"}, CoverageVersion: "cov-5",
	}
	if _, err := svc.Create(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, req); err != nil {
		t.Fatal(err)
	}
	req.ID = "w-other"
	if _, err := svc.Create(ctx, req); err == nil {
		t.Fatal("expected conflict for second active withdrawal on same admission")
	}
}

func TestForceCancelPreventsLossless(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := newService(t)
	_, err := svc.Create(ctx, withdrawal.CreateRequest{
		ID: "w-fc", ReleaseGroup: "rg", InstanceID: "dp-6",
		AdmissionGeneration: "15", SessionGeneration: "s6",
		IngressCoverage: []string{"l7-a"}, CoverageVersion: "cov-6",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConfirmIngress(ctx, "w-fc", withdrawal.IngressConfirmation{
		Evidence: withdrawal.EvidenceHandoff, CoverageVersion: "cov-6",
	}); err != nil {
		t.Fatal(err)
	}
	op, err := svc.RecordDrainReport(ctx, withdrawal.DrainReport{
		WithdrawalID: "w-fc", Draining: true, InstanceDrained: true, ForceCancelCount: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if op.LosslessComplete || op.ForceCancelCount != 2 {
		t.Fatalf("force cancel must not be lossless: %+v", op)
	}
}

func TestExpireKeepsAuditableState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := newService(t)
	expires := time.Now().UTC().Add(-time.Minute)
	_, err := svc.Create(ctx, withdrawal.CreateRequest{
		ID: "w-exp", ReleaseGroup: "rg", InstanceID: "dp-7",
		AdmissionGeneration: "16", SessionGeneration: "s7",
		IngressCoverage: []string{"l7-a"}, CoverageVersion: "cov-7",
		ExpiresAt: expires,
	})
	if err != nil {
		t.Fatal(err)
	}
	op, err := svc.Expire(ctx, "w-exp", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if op.State != withdrawal.StateExpired || len(op.Events) == 0 {
		t.Fatalf("expected expired auditable op: %+v", op)
	}
}

func TestSchemaRollbackAndPluginRetention(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	err := withdrawal.ValidateSchemaChange(withdrawal.SchemaChange{
		Component: "store", From: "1", To: "2", Phase: withdrawal.SchemaExpand,
		ReadableBy: []string{"cp-old", "cp-new"}, WritableBy: []string{"cp-old", "cp-new"},
	}, []string{"cp-old"}, now)
	if err != nil {
		t.Fatal(err)
	}
	err = withdrawal.ValidateSchemaChange(withdrawal.SchemaChange{
		Component: "store", From: "2", To: "3", Phase: withdrawal.SchemaContract,
		ReadableBy: []string{"cp-old"}, RollbackUntil: now.Add(time.Hour),
	}, []string{"cp-old"}, now)
	if err == nil {
		t.Fatal("contract inside rollback window must fail")
	}
	err = withdrawal.ValidateRollback(withdrawal.RollingStep{
		Target: withdrawal.TargetControlPlane, HostFirst: true,
		CompatibleRevision: "rev-compat", MinRevocationWatermark: 5,
		MinAdmissionGeneration: "10",
	}, 5, "10")
	if err != nil {
		t.Fatal(err)
	}
	if withdrawal.MayReclaimPlugin(withdrawal.PluginRetention{
		Version: "v1", SameVersionLeases: 1, Drained: true,
	}) {
		t.Fatal("must retain plugin with same-version leases")
	}
}

func TestExpireAllAdvancesOverdueOperations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, _ := newService(t)
	future := time.Now().Add(time.Hour)
	if _, err := svc.Create(ctx, withdrawal.CreateRequest{
		ID: "w-expire", ReleaseGroup: "rg", InstanceID: "dp-1",
		AdmissionGeneration: "11", CoverageVersion: "cov-1", ExpiresAt: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, withdrawal.CreateRequest{
		ID: "w-future", ReleaseGroup: "rg", InstanceID: "dp-2",
		AdmissionGeneration: "12", CoverageVersion: "cov-2", ExpiresAt: future,
	}); err != nil {
		t.Fatal(err)
	}

	expired, err := svc.ExpireAll(ctx, time.Now().Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(expired) != 1 || expired[0].ID != "w-expire" || expired[0].State != withdrawal.StateExpired {
		t.Fatalf("expired operations = %+v", expired)
	}
	if err := svc.MayReplace(expired[0]); err == nil {
		t.Fatal("expired operation must not allow replacement")
	}
	second, err := svc.ExpireAll(ctx, time.Now().Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 0 {
		t.Fatalf("second scan wrote terminal state again: %+v", second)
	}
}

func newService(t *testing.T) (*withdrawal.Service, *fakeDispatcher, *fakeGate) {
	t.Helper()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "withdrawal.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	svc := withdrawal.New(st)
	dispatcher := &fakeDispatcher{}
	gate := &fakeGate{}
	svc.SetDispatcher(dispatcher)
	svc.SetGateClearer(gate)
	return svc, dispatcher, gate
}
