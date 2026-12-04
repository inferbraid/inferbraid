package sync_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/control/sync"
)

func TestHubHelloRoundTrip(t *testing.T) {
	t.Parallel()
	h := sync.NewHub(nil, []string{"sync/v1"})
	s := h.Connect("default", "dp-1")
	out, err := h.Handle(context.Background(), s, syncv1.ControlMessage{
		Hello: &syncv1.Hello{SyncVersions: []string{"sync/v1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].HelloAck == nil {
		t.Fatalf("responses = %+v", out)
	}
	if out[0].HelloAck.SessionGeneration == "" {
		t.Fatal("expected session generation")
	}
}

func TestHubDispatchesCommittedAndCandidateViews(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	h := sync.NewHub(st, []string{"sync/v1"})

	record, err := h.BeginRelease(ctx, "default", release.ReleaseRequest{
		ReleaseID:         "rel-1",
		CandidateRevision: "rev-1",
		PlanDigest:        "sha256:one",
		Plan:              []byte(`{"revision":"rev-1"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != release.StatusConverged {
		t.Fatalf("status = %q", record.Status)
	}

	session := h.Connect("default", "dp-1")
	out, err := h.Handle(ctx, session, syncv1.ControlMessage{
		Hello: &syncv1.Hello{SyncVersions: []string{"sync/v1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[0].HelloAck == nil || out[1].Activate == nil {
		t.Fatalf("hello responses = %+v", out)
	}
	hello := out[0].HelloAck
	activate := out[1].Activate
	if _, err := h.Handle(ctx, session, syncv1.ControlMessage{Applied: &syncv1.Applied{
		ReleaseID:         activate.ReleaseID,
		ReleaseGroup:      activate.ReleaseGroup,
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: hello.SessionGeneration,
	}}); err != nil {
		t.Fatal(err)
	}
	out, err = h.Handle(ctx, session, syncv1.ControlMessage{RequestAdmission: &syncv1.RequestAdmission{
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: hello.SessionGeneration,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].AdmissionGranted == nil {
		t.Fatalf("admission responses = %+v", out)
	}

	_, err = h.BeginRelease(ctx, "default", release.ReleaseRequest{
		ReleaseID:         "rel-2",
		BaseRevision:      "rev-1",
		CandidateRevision: "rev-2",
		PlanDigest:        "sha256:two",
		Plan:              []byte(`{"revision":"rev-2"}`),
		WarmDeadline:      time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	pending := h.Drain(session)
	if len(pending) != 1 || pending[0].Prepare == nil {
		t.Fatalf("candidate dispatch = %+v", pending)
	}
	if pending[0].Prepare.SessionGeneration != hello.SessionGeneration {
		t.Fatalf("prepare session = %q", pending[0].Prepare.SessionGeneration)
	}
}

func TestOldSessionAppliedCannotChangeCurrentMember(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := sync.NewHub(nil, []string{"sync/v1"})
	oldSession := h.Connect("default", "dp-1")
	oldOut, err := h.Handle(ctx, oldSession, syncv1.ControlMessage{
		Hello: &syncv1.Hello{SyncVersions: []string{"sync/v1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	replacement := h.Connect("default", "dp-1")
	newOut, err := h.Handle(ctx, replacement, syncv1.ControlMessage{
		Hello: &syncv1.Hello{SyncVersions: []string{"sync/v1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if oldOut[0].HelloAck.SessionGeneration == newOut[0].HelloAck.SessionGeneration {
		t.Fatal("replacement reused session generation")
	}
	out, err := h.Handle(ctx, oldSession, syncv1.ControlMessage{Applied: &syncv1.Applied{
		Revision:          "old",
		PlanDigest:        "old",
		SessionGeneration: oldOut[0].HelloAck.SessionGeneration,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].Nack == nil || out[0].Nack.Reason != "stale_session" {
		t.Fatalf("old session response = %+v", out)
	}
}
