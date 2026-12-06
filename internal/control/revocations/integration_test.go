package revocations_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestRevocationBeatsConcurrentReleaseCommitAndSurvivesTakeover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "revocation-integration.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })

	coordinator, err := release.OpenCoordinator(ctx, "group-a", st, []string{"sync/v1"})
	if err != nil {
		t.Fatal(err)
	}
	instance, session, admission := bootstrapReleaseMember(ctx, t, coordinator)
	if _, err := coordinator.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-2",
		BaseRevision:      "rev-1",
		CandidateRevision: "rev-2",
		PlanDigest:        "sha256:two",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-2"}`),
		WarmDeadline:      time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	authority := controlrev.NewAuthority(st)
	advanced := make(chan struct{})
	proceed := make(chan struct{})
	authority.SetWatermarkAdvancer(func(ctx context.Context, tx store.Txn, group string, watermark uint64) error {
		if err := coordinator.AdvanceRevocationWatermarkTx(ctx, tx, group, watermark); err != nil {
			return err
		}
		close(advanced)
		<-proceed
		return nil
	})
	authority.SetWatermarkObserver(coordinator.ObserveRevocationWatermark)

	revokeErr := make(chan error, 1)
	go func() {
		_, err := authority.Revoke(ctx, controlrev.Request{
			RequestID:    "req-1",
			ReleaseGroup: "group-a",
			Kind:         controlrev.KindCredential,
			VersionID:    "default/upstream@v1",
		})
		revokeErr <- err
	}()

	select {
	case <-advanced:
	case <-time.After(2 * time.Second):
		t.Fatal("revocation gate was not advanced")
	}
	prepared := make(chan error, 1)
	go func() {
		nack, err := coordinator.HandlePrepared(ctx, instance, syncv1.Prepared{
			ReleaseID:           "rel-2",
			CandidateRevision:   "rev-2",
			PlanDigest:          "sha256:two",
			AdmissionGeneration: admission,
			SessionGeneration:   session,
		})
		if err != nil {
			prepared <- err
			return
		}
		if nack == nil || nack.Reason != "revocation_changed" {
			prepared <- errors.New("stale candidate was not rejected by revocation watermark")
			return
		}
		prepared <- nil
	}()
	close(proceed)

	if err := <-revokeErr; err != nil {
		t.Fatal(err)
	}
	if err := <-prepared; err != nil {
		t.Fatal(err)
	}
	snapshot := coordinator.Snapshot()
	if snapshot.CommittedRevision != "rev-1" {
		t.Fatalf("old candidate committed after revocation: %q", snapshot.CommittedRevision)
	}
	if snapshot.RevocationWatermark != 1 {
		t.Fatalf("gate watermark = %d", snapshot.RevocationWatermark)
	}
	if snapshot.Releases["rel-2"].Status != release.StatusFailed {
		t.Fatalf("stale release status = %q", snapshot.Releases["rel-2"].Status)
	}

	takeover, err := release.OpenCoordinator(ctx, "group-a", st, []string{"sync/v1"})
	if err != nil {
		t.Fatal(err)
	}
	if takeover.Snapshot().RevocationWatermark != 1 {
		t.Fatalf("takeover lost revocation watermark: %+v", takeover.Snapshot())
	}
	if err := takeover.AdvanceRevocationWatermark(ctx, 0); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("takeover accepted watermark rollback: %v", err)
	}
}

func bootstrapReleaseMember(
	ctx context.Context,
	t *testing.T,
	coordinator *release.Coordinator,
) (instanceID, sessionGeneration, admissionGeneration string) {
	t.Helper()
	instanceID = "dp-1"
	record, err := coordinator.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-1",
		CandidateRevision: "rev-1",
		PlanDigest:        "sha256:one",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-1"}`),
		WarmDeadline:      time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != release.StatusConverged {
		t.Fatalf("bootstrap status = %q", record.Status)
	}
	ack, nack, err := coordinator.HandleHello(ctx, syncv1.Hello{
		InstanceID:   instanceID,
		SyncVersions: []string{"sync/v1"},
	})
	if err != nil || nack != nil {
		t.Fatalf("hello: nack=%+v err=%v", nack, err)
	}
	var activate syncv1.Activate
	for _, message := range coordinator.CommandsForMember(instanceID) {
		if message.Activate != nil {
			activate = *message.Activate
			break
		}
	}
	if activate.Revision == "" {
		t.Fatal("member did not receive an activate command")
	}
	if nack, err := coordinator.HandleAppliedForSession(ctx, instanceID, syncv1.Applied{
		ReleaseID:         activate.ReleaseID,
		ReleaseGroup:      activate.ReleaseGroup,
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: ack.SessionGeneration,
	}); err != nil || nack != nil {
		t.Fatalf("apply: nack=%+v err=%v", nack, err)
	}
	grant, nack, err := coordinator.HandleRequestAdmissionForSession(ctx, instanceID, syncv1.RequestAdmission{
		ReleaseID:         activate.ReleaseID,
		ReleaseGroup:      activate.ReleaseGroup,
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: ack.SessionGeneration,
	})
	if err != nil || nack != nil || grant == nil {
		t.Fatalf("admission: grant=%+v nack=%+v err=%v", grant, nack, err)
	}
	return instanceID, ack.SessionGeneration, grant.AdmissionGeneration
}
