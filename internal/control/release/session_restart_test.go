package release_test

import (
	"path/filepath"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
)

func TestEmptyHelloReissuesCommittedPlanAndPreservesDrainReferences(t *testing.T) {
	t.Run("old session still recorded", func(t *testing.T) { testRestartPreservesDrainReferences(t, false) })
	t.Run("old session lost", func(t *testing.T) { testRestartPreservesDrainReferences(t, true) })
}

func testRestartPreservesDrainReferences(t *testing.T, lost bool) {
	t.Helper()
	ctx := t.Context()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	const id = "dp-1"
	c, err := release.OpenCoordinator(ctx, "default", st, []string{"sync/v1"})
	if err != nil {
		t.Fatal(err)
	}
	session := bootstrapMember(t, ctx, c)
	member := c.Snapshot().Members[id]
	_, err = c.BeginRelease(ctx, release.ReleaseRequest{
		ReleaseID: "rel-2", BaseRevision: "rev-1", CandidateRevision: "rev-2",
		PlanDigest: "sha256:two", WarmDeadline: time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	nack, err := c.HandlePrepared(ctx, id, syncv1.Prepared{
		ReleaseID: "rel-2", CandidateRevision: "rev-2", PlanDigest: "sha256:two",
		AdmissionGeneration: member.AdmissionGeneration, SessionGeneration: session,
	})
	if err != nil || nack != nil {
		t.Fatalf("prepare: nack=%+v err=%v", nack, err)
	}
	apply := syncv1.Applied{ReleaseID: "rel-2", Revision: "rev-2", PlanDigest: "sha256:two", SessionGeneration: session}
	if nack, err := c.HandleAppliedForSession(ctx, id, apply); err != nil || nack != nil {
		t.Fatalf("apply: nack=%+v err=%v", nack, err)
	}
	wantState := release.MemberReady
	if lost {
		if err := c.HandleSessionLoss(ctx, id, session); err != nil {
			t.Fatal(err)
		}
		wantState = release.MemberUnknown
	}
	// The new control connection can be served by a different CP.
	c, err = release.OpenCoordinator(ctx, "default", st, []string{"sync/v1"})
	if err != nil {
		t.Fatal(err)
	}
	hello, nack, err := c.HandleHello(ctx, syncv1.Hello{InstanceID: id, SyncVersions: []string{"sync/v1"}})
	if err != nil || nack != nil {
		t.Fatalf("restart Hello: nack=%+v err=%v", nack, err)
	}
	if activate := currentActivate(t, c, id); activate.Revision != "rev-2" || activate.SessionGeneration != hello.SessionGeneration {
		t.Fatalf("restart Activate = %+v", activate)
	}
	member = c.Snapshot().Members[id]
	if member.State != wantState || !member.AwaitingApply || member.AppliedRevision != "rev-2" || c.PlanDrained("rev-1") {
		t.Fatalf("restart changed old traffic evidence: member=%+v refs=%+v", member, c.Snapshot().PlanReferences)
	}
	if nack, err := c.HandleAppliedForSession(ctx, id, apply); err != nil || nack == nil || nack.Reason != "stale_session" {
		t.Fatalf("old session apply: nack=%+v err=%v", nack, err)
	}
	admission := syncv1.RequestAdmission{Revision: "rev-2", PlanDigest: "sha256:two", SessionGeneration: hello.SessionGeneration}
	if grant, nack, err := c.HandleRequestAdmissionForSession(ctx, id, admission); err != nil ||
		grant != nil || nack == nil || nack.Reason != "apply_first" {
		t.Fatalf("admission before local apply: grant=%+v nack=%+v err=%v", grant, nack, err)
	}
	apply.SessionGeneration = hello.SessionGeneration
	if nack, err := c.HandleAppliedForSession(ctx, id, apply); err != nil || nack != nil {
		t.Fatalf("new apply: nack=%+v err=%v", nack, err)
	}
	if grant, nack, err := c.HandleRequestAdmissionForSession(ctx, id, admission); err != nil || nack != nil || grant == nil {
		t.Fatalf("new admission: grant=%+v nack=%+v err=%v", grant, nack, err)
	}
	if c.PlanDrained("rev-1") {
		t.Fatal("new admission discarded old drain reference")
	}
}
