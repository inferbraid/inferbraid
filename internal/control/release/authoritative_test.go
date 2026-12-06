package release_test

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestCandidateAndCommittedStateRecoverAfterReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "release.db")
	st, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := release.OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	bootstrapMember(t, ctx, c)

	deadline := time.Now().UTC().Add(time.Hour).Round(0)
	req := release.ReleaseRequest{
		ReleaseID:         "rel-2",
		BaseRevision:      "rev-1",
		CandidateRevision: "rev-2",
		PlanDigest:        "sha256:two",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-2"}`),
		WarmDeadline:      deadline,
	}
	record, err := c.BeginRelease(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != release.StatusWarming {
		t.Fatalf("status = %q", record.Status)
	}
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}

	st, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	recovered, err := release.OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	snap := recovered.Snapshot()
	if snap.CommittedRevision != "rev-1" {
		t.Fatalf("committed revision = %q", snap.CommittedRevision)
	}
	if snap.Warming == nil || snap.Warming.Prepare.ReleaseID != "rel-2" {
		t.Fatalf("warming = %+v", snap.Warming)
	}
	got := snap.Releases["rel-2"]
	if !got.WarmDeadline.Equal(deadline) {
		t.Fatalf("deadline = %s, want %s", got.WarmDeadline, deadline)
	}
}

func TestEmptyGroupCommitsAndAdmissionRetryIsStable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	c, err := release.OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err := c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-1",
		CandidateRevision: "rev-1",
		PlanDigest:        "sha256:one",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-1"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != release.StatusConverged {
		t.Fatalf("status = %q", record.Status)
	}

	hello, nack, err := c.HandleHello(ctx, syncv1.Hello{
		InstanceID:   "dp-1",
		SyncVersions: []string{"sync/v1"},
	})
	if err != nil || nack != nil {
		t.Fatalf("hello: ack=%+v nack=%+v err=%v", hello, nack, err)
	}
	if c.Snapshot().Members["dp-1"].State != release.MemberPending {
		t.Fatal("Hello alone admitted the member")
	}
	activate := currentActivate(t, c, "dp-1")
	if nack, err := c.HandleAppliedForSession(ctx, "dp-1", syncv1.Applied{
		ReleaseID:         activate.ReleaseID,
		ReleaseGroup:      activate.ReleaseGroup,
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: hello.SessionGeneration,
	}); err != nil || nack != nil {
		t.Fatalf("applied: nack=%+v err=%v", nack, err)
	}
	request := syncv1.RequestAdmission{
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: hello.SessionGeneration,
	}
	first, nack, err := c.HandleRequestAdmissionForSession(ctx, "dp-1", request)
	if err != nil || nack != nil {
		t.Fatalf("first admission: grant=%+v nack=%+v err=%v", first, nack, err)
	}
	second, nack, err := c.HandleRequestAdmissionForSession(ctx, "dp-1", request)
	if err != nil || nack != nil {
		t.Fatalf("retry admission: grant=%+v nack=%+v err=%v", second, nack, err)
	}
	if first.AdmissionGeneration != second.AdmissionGeneration {
		t.Fatalf("retry changed generation: %q -> %q", first.AdmissionGeneration, second.AdmissionGeneration)
	}
}

func TestSessionReplacementRequiresFreshPreparedACK(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "replace.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	c, err := release.OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	oldSession := bootstrapMember(t, ctx, c)
	_, err = c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-2",
		BaseRevision:      "rev-1",
		CandidateRevision: "rev-2",
		PlanDigest:        "sha256:two",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-2"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	replacement, nack, err := c.HandleHello(ctx, syncv1.Hello{
		InstanceID:      "dp-1",
		AppliedRevision: "rev-1",
		SyncVersions:    []string{"sync/v1"},
	})
	if err != nil || nack != nil {
		t.Fatalf("replacement hello: nack=%+v err=%v", nack, err)
	}
	stale, err := c.HandlePrepared(ctx, "dp-1", syncv1.Prepared{
		ReleaseID:           "rel-2",
		CandidateRevision:   "rev-2",
		PlanDigest:          "sha256:two",
		AdmissionGeneration: "1",
		SessionGeneration:   oldSession,
	})
	if err != nil {
		t.Fatal(err)
	}
	if stale == nil || stale.Reason != "stale_session" {
		t.Fatalf("stale ack = %+v", stale)
	}
	if c.Snapshot().CommittedRevision != "rev-1" {
		t.Fatal("stale ACK moved desired revision")
	}
	fresh, err := c.HandlePrepared(ctx, "dp-1", syncv1.Prepared{
		ReleaseID:           "rel-2",
		CandidateRevision:   "rev-2",
		PlanDigest:          "sha256:two",
		AdmissionGeneration: "1",
		SessionGeneration:   replacement.SessionGeneration,
	})
	if err != nil || fresh != nil {
		t.Fatalf("fresh ack: nack=%+v err=%v", fresh, err)
	}
	if c.Snapshot().CommittedRevision != "rev-2" {
		t.Fatal("fresh ACK did not commit")
	}
}

func TestNACKExpiryAndRevocationDoNotMoveDesiredRevision(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fail func(context.Context, *release.Coordinator) error
	}{
		{
			name: "nack",
			fail: func(ctx context.Context, c *release.Coordinator) error {
				return c.HandleNack(ctx, "dp-1", syncv1.Nack{
					ReleaseID: "rel-2",
					Stage:     "prepare",
					Reason:    "plugin_warm_failed",
				})
			},
		},
		{
			name: "expiry",
			fail: func(ctx context.Context, c *release.Coordinator) error {
				return c.ExpireWarming(ctx, time.Now().Add(2*time.Hour))
			},
		},
		{
			name: "revocation",
			fail: func(ctx context.Context, c *release.Coordinator) error {
				if err := c.AdvanceRevocationWatermark(ctx, 2); err != nil {
					return err
				}
				nack, err := c.HandlePrepared(ctx, "dp-1", syncv1.Prepared{
					ReleaseID:           "rel-2",
					CandidateRevision:   "rev-2",
					PlanDigest:          "sha256:two",
					AdmissionGeneration: "1",
					SessionGeneration:   c.Snapshot().Members["dp-1"].SessionGeneration,
				})
				if err != nil {
					return err
				}
				if nack == nil || nack.Reason != "revocation_changed" {
					return errors.New("expected revocation_changed nack")
				}
				return nil
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st, err := sqlite.Open(filepath.Join(t.TempDir(), "failure.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close(ctx) })
			c, err := release.OpenCoordinator(ctx, "default", st, nil)
			if err != nil {
				t.Fatal(err)
			}
			bootstrapMember(t, ctx, c)
			deadline := time.Now().Add(time.Hour)
			if tt.name == "expiry" {
				deadline = time.Now().Add(time.Minute)
			}
			_, err = c.BeginRelease(ctx, release.ReleaseRequest{
				ReleaseID:         "rel-2",
				BaseRevision:      "rev-1",
				CandidateRevision: "rev-2",
				PlanDigest:        "sha256:two",
				Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-2"}`),
				WarmDeadline:      deadline,
			})
			if err != nil {
				t.Fatal(err)
			}
			before := c.Snapshot()
			if err := tt.fail(ctx, c); err != nil {
				t.Fatal(err)
			}
			after := c.Snapshot()
			if after.CommittedRevision != before.CommittedRevision {
				t.Fatalf("desired changed: %q -> %q", before.CommittedRevision, after.CommittedRevision)
			}
			if !reflect.DeepEqual(after.Releases["rel-2"].Gate, before.Releases["rel-2"].Gate) {
				t.Fatalf("gate changed: before=%+v after=%+v",
					before.Releases["rel-2"].Gate, after.Releases["rel-2"].Gate)
			}
			if after.Releases["rel-2"].Status != release.StatusFailed {
				t.Fatalf("status = %q", after.Releases["rel-2"].Status)
			}
		})
	}
}

func TestSameReleaseIDIsIdempotentButDifferentContentConflicts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "idempotent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	c, err := release.OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := release.ReleaseRequest{
		ReleaseID:         "rel-1",
		CandidateRevision: "rev-1",
		PlanDigest:        "sha256:one",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-1"}`),
		WarmDeadline:      time.Now().Add(time.Minute).Round(0),
	}
	first, err := c.BeginRelease(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.BeginRelease(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != again.Status || first.CandidateRevision != again.CandidateRevision {
		t.Fatalf("idempotent result changed: %+v %+v", first, again)
	}
	if err := c.AdvanceRevocationWatermark(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := c.BeginRelease(ctx, req); err != nil {
		t.Fatalf("later revocation changed idempotent release result: %v", err)
	}
	req.PlanDigest = "sha256:different"
	if _, err := c.BeginRelease(ctx, req); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
}

func TestConcurrentAdmissionAndCommitCannotBypassWarmingGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "concurrent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	c, err := release.OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	session1 := bootstrapMember(t, ctx, c)
	hello2, nack, err := c.HandleHello(ctx, syncv1.Hello{
		InstanceID:   "dp-2",
		SyncVersions: []string{"sync/v1"},
	})
	if err != nil || nack != nil {
		t.Fatalf("dp-2 hello: nack=%+v err=%v", nack, err)
	}
	if nack, err := c.HandleAppliedForSession(ctx, "dp-2", syncv1.Applied{
		ReleaseID:         "rel-1",
		ReleaseGroup:      "default",
		Revision:          "rev-1",
		PlanDigest:        "sha256:one",
		SessionGeneration: hello2.SessionGeneration,
	}); err != nil || nack != nil {
		t.Fatalf("dp-2 applied: nack=%+v err=%v", nack, err)
	}
	_, err = c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-2",
		BaseRevision:      "rev-1",
		CandidateRevision: "rev-2",
		PlanDigest:        "sha256:two",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-2"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	var preparedNack *syncv1.Nack
	var preparedErr error
	var admission *syncv1.AdmissionGranted
	var admissionNack *syncv1.Nack
	var admissionErr error
	go func() {
		defer wg.Done()
		preparedNack, preparedErr = c.HandlePrepared(ctx, "dp-1", syncv1.Prepared{
			ReleaseID:           "rel-2",
			CandidateRevision:   "rev-2",
			PlanDigest:          "sha256:two",
			AdmissionGeneration: "1",
			SessionGeneration:   session1,
		})
	}()
	go func() {
		defer wg.Done()
		admission, admissionNack, admissionErr = c.HandleRequestAdmissionForSession(ctx, "dp-2", syncv1.RequestAdmission{
			Revision:          "rev-1",
			PlanDigest:        "sha256:one",
			SessionGeneration: hello2.SessionGeneration,
		})
	}()
	wg.Wait()
	if preparedErr != nil || preparedNack != nil {
		t.Fatalf("prepared: nack=%+v err=%v", preparedNack, preparedErr)
	}
	if admissionErr != nil {
		t.Fatal(admissionErr)
	}
	if admission != nil || admissionNack == nil {
		t.Fatalf("admission crossed commit: grant=%+v nack=%+v", admission, admissionNack)
	}
	snap := c.Snapshot()
	if snap.CommittedRevision != "rev-2" {
		t.Fatalf("committed revision = %q", snap.CommittedRevision)
	}
	if snap.Members["dp-2"].State != release.MemberPending {
		t.Fatalf("dp-2 state = %q", snap.Members["dp-2"].State)
	}
}

func TestAbnormalLossFailsCandidateAndUnknownBlocksNextWarm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "loss.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	c, err := release.OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	session := bootstrapMember(t, ctx, c)
	_, err = c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-2",
		BaseRevision:      "rev-1",
		CandidateRevision: "rev-2",
		PlanDigest:        "sha256:two",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-2"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.HandleSessionLoss(ctx, "dp-1", session); err != nil {
		t.Fatal(err)
	}
	snap := c.Snapshot()
	if snap.CommittedRevision != "rev-1" ||
		snap.Releases["rel-2"].Status != release.StatusFailed ||
		snap.Members["dp-1"].State != release.MemberUnknown {
		t.Fatalf("loss state = %+v", snap)
	}
	_, err = c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-3",
		BaseRevision:      "rev-1",
		CandidateRevision: "rev-3",
		PlanDigest:        "sha256:three",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-3"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	})
	if err == nil {
		t.Fatal("Unknown member did not block next warm")
	}
	if c.Snapshot().CommittedRevision != "rev-1" {
		t.Fatal("blocked warm changed desired revision")
	}
}

func TestOldPlanDrainsOnlyAfterLastReference(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "drain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	c, err := release.OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	session := bootstrapMember(t, ctx, c)
	if err := c.AcquirePlanReference(ctx, "rev-1", "request-1"); err != nil {
		t.Fatal(err)
	}
	_, err = c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-2",
		BaseRevision:      "rev-1",
		CandidateRevision: "rev-2",
		PlanDigest:        "sha256:two",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-2"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	nack, err := c.HandlePrepared(ctx, "dp-1", syncv1.Prepared{
		ReleaseID:           "rel-2",
		CandidateRevision:   "rev-2",
		PlanDigest:          "sha256:two",
		AdmissionGeneration: "1",
		SessionGeneration:   session,
	})
	if err != nil || nack != nil {
		t.Fatalf("prepared: nack=%+v err=%v", nack, err)
	}
	if c.PlanDrained("rev-1") {
		t.Fatal("old plan drained with live references")
	}
	nack, err = c.HandleDrainedForSession(ctx, "dp-1", syncv1.Drained{
		ReleaseGroup:      "default",
		Revision:          "rev-1",
		PlanDigest:        "sha256:one",
		SessionGeneration: session,
	})
	if err != nil || nack != nil {
		t.Fatalf("drained: nack=%+v err=%v", nack, err)
	}
	if c.PlanDrained("rev-1") {
		t.Fatal("request reference was ignored")
	}
	if err := c.ReleasePlanReference(ctx, "rev-1", "request-1"); err != nil {
		t.Fatal(err)
	}
	if !c.PlanDrained("rev-1") {
		t.Fatal("old plan remained pinned after final reference")
	}
}

func TestExpireWarmingAllRejectsLateAcknowledgement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "expiry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	c, err := release.OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	session := bootstrapMember(t, ctx, c)
	deadline := time.Now().UTC().Add(time.Minute).Round(0)
	record, err := c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID:         "rel-expire",
		RequestID:         "retry-key",
		InputFingerprint:  "sha256:input",
		BaseRevision:      "rev-1",
		CandidateRevision: "rev-2",
		PlanDigest:        "sha256:two",
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-2"}`),
		WarmDeadline:      deadline,
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != release.StatusWarming {
		t.Fatalf("status before expiry = %q", record.Status)
	}
	if err := c.ExpireWarmingAll(ctx, deadline.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	snapshot := c.Snapshot()
	expired := snapshot.Releases["rel-expire"]
	if expired.Status != release.StatusFailed || expired.FailureReason != "warm_deadline_exceeded" {
		t.Fatalf("expired release = %+v", expired)
	}
	if !expired.WarmDeadline.Equal(deadline) || snapshot.CommittedRevision != "rev-1" {
		t.Fatalf("deadline or desired pointer changed: %+v", snapshot)
	}
	if member := snapshot.Members["dp-1"]; member.State != release.MemberUnknown {
		t.Fatalf("member after expiry = %+v", member)
	}
	nack, err := c.HandlePrepared(ctx, "dp-1", syncv1.Prepared{
		ReleaseID: "rel-expire", CandidateRevision: "rev-2", PlanDigest: "sha256:two",
		AdmissionGeneration: snapshot.Members["dp-1"].AdmissionGeneration,
		SessionGeneration:   session,
	})
	if err != nil || nack == nil {
		t.Fatalf("late ACK nack=%+v err=%v", nack, err)
	}
	if got := c.Snapshot().Releases["rel-expire"].Status; got != release.StatusFailed {
		t.Fatalf("late ACK changed status to %q", got)
	}
}

func bootstrapMember(t *testing.T, ctx context.Context, c *release.Coordinator) string { //nolint:revive // Test helpers conventionally take testing.T first.
	t.Helper()
	const instanceID = "dp-1"
	record, err := c.BeginRelease(ctx, release.ReleaseRequest{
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
	hello, nack, err := c.HandleHello(ctx, syncv1.Hello{
		InstanceID:   instanceID,
		SyncVersions: []string{"sync/v1"},
	})
	if err != nil || nack != nil {
		t.Fatalf("hello: nack=%+v err=%v", nack, err)
	}
	activate := currentActivate(t, c, instanceID)
	if nack, err := c.HandleAppliedForSession(ctx, instanceID, syncv1.Applied{
		ReleaseID:         activate.ReleaseID,
		ReleaseGroup:      activate.ReleaseGroup,
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: hello.SessionGeneration,
	}); err != nil || nack != nil {
		t.Fatalf("apply: nack=%+v err=%v", nack, err)
	}
	grant, nack, err := c.HandleRequestAdmissionForSession(ctx, instanceID, syncv1.RequestAdmission{
		ReleaseID:         activate.ReleaseID,
		ReleaseGroup:      activate.ReleaseGroup,
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: hello.SessionGeneration,
	})
	if err != nil || nack != nil || grant == nil {
		t.Fatalf("admission: grant=%+v nack=%+v err=%v", grant, nack, err)
	}
	return hello.SessionGeneration
}

func currentActivate(t *testing.T, c *release.Coordinator, instanceID string) syncv1.Activate {
	t.Helper()
	for _, msg := range c.CommandsForMember(instanceID) {
		if msg.Activate != nil {
			return *msg.Activate
		}
	}
	t.Fatal("missing Activate command")
	return syncv1.Activate{}
}
