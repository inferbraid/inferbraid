package sync_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	controlrev "github.com/inferbraid/inferbraid/internal/control/revocations"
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
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-1"}`),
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
	unboundApplied := &syncv1.Applied{Revision: activate.Revision, PlanDigest: activate.PlanDigest}
	out, err = h.Handle(ctx, session, syncv1.ControlMessage{Applied: unboundApplied})
	if err != nil || len(out) != 1 || out[0].Nack == nil || out[0].Nack.Reason != "stale_session" {
		t.Fatalf("applied without generation = %+v, error %v", out, err)
	}
	if unboundApplied.SessionGeneration != "" {
		t.Fatal("hub filled in a missing session generation")
	}
	if member := h.Coordinator("default").Snapshot().Members["dp-1"]; member.AppliedRevision != "" {
		t.Fatalf("applied without generation changed membership: %+v", member)
	}
	if _, err := h.Handle(ctx, session, syncv1.ControlMessage{Applied: &syncv1.Applied{
		ReleaseID:         activate.ReleaseID,
		ReleaseGroup:      activate.ReleaseGroup,
		Revision:          activate.Revision,
		PlanDigest:        activate.PlanDigest,
		SessionGeneration: hello.SessionGeneration,
	}}); err != nil {
		t.Fatal(err)
	}
	unboundAdmission := &syncv1.RequestAdmission{Revision: activate.Revision, PlanDigest: activate.PlanDigest}
	out, err = h.Handle(ctx, session, syncv1.ControlMessage{RequestAdmission: unboundAdmission})
	if err != nil || len(out) != 1 || out[0].Nack == nil || out[0].Nack.Reason != "stale_session" {
		t.Fatalf("admission without generation = %+v, error %v", out, err)
	}
	out, err = h.Handle(ctx, session, syncv1.ControlMessage{Drained: &syncv1.Drained{Revision: activate.Revision}})
	if err != nil || len(out) != 1 || out[0].Nack == nil || out[0].Nack.Reason != "stale_session" {
		t.Fatalf("drained without generation = %+v, error %v", out, err)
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
		Plan:              []byte(`{"schemaVersion":"plan/v1","revision":"rev-2"}`),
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

func TestHubDoesNotDeliverQueuedPlanToReplacedSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := sync.NewHub(nil, nil)
	old := h.Connect("default", "dp")
	hello := func(session *sync.Session, versions []string) []syncv1.ControlMessage {
		t.Helper()
		out, err := h.Handle(ctx, session, syncv1.ControlMessage{Hello: &syncv1.Hello{
			SyncVersions: []string{"sync/v1"}, PlanVersions: versions,
		}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := hello(old, nil); len(out) != 1 || out[0].HelloAck == nil {
		t.Fatalf("legacy Hello = %+v", out)
	}
	if _, err := h.BeginRelease(ctx, "default", release.ReleaseRequest{
		ReleaseID: "one", CandidateRevision: "one", PlanDigest: "digest-one",
		Plan: []byte(`{"schemaVersion":"plan/v1","revision":"one"}`), WarmDeadline: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	incompatible := h.Connect("default", "dp")
	if out := hello(incompatible, []string{"plan/v2"}); len(out) != 1 || out[0].Nack == nil || out[0].Nack.Reason != "no_common_plan_version" {
		t.Fatalf("incompatible Hello received plan commands: %+v", out)
	}
	current := h.Connect("default", "dp")
	if out := hello(current, []string{"plan/v1"}); len(out) != 2 || out[0].HelloAck == nil ||
		out[1].Activate == nil || out[1].Activate.SessionGeneration != current.Generation {
		t.Fatalf("replacement did not receive committed v1: %+v", out)
	}
	if out := h.Drain(old); len(out) != 0 {
		t.Fatalf("replaced session received queued Activate: %+v", out)
	}
}

func TestHubDoesNotDeliverPlanToReplacementWithoutCapabilities(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := sync.NewHub(nil, nil)
	old := h.Connect("default", "dp")
	hello := func(session *sync.Session, caps []string) []syncv1.ControlMessage {
		t.Helper()
		out, err := h.Handle(ctx, session, syncv1.ControlMessage{Hello: &syncv1.Hello{
			SyncVersions: []string{"sync/v1"}, Capabilities: caps,
		}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := hello(old, []string{"chat.v1@1"}); len(out) != 1 || out[0].HelloAck == nil {
		t.Fatalf("capable Hello = %+v", out)
	}
	if _, err := h.BeginRelease(ctx, "default", release.ReleaseRequest{
		ReleaseID: "one", CandidateRevision: "one", PlanDigest: "digest-one",
		Plan:         []byte(`{"schemaVersion":"plan/v1","requiredCapabilities":[{"name":"chat.v1","version":"1"}]}`),
		WarmDeadline: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	current := h.Connect("default", "dp")
	if out := hello(current, nil); len(out) != 1 || out[0].HelloAck == nil {
		t.Fatalf("replacement without capabilities should receive only HelloAck: %+v", out)
	}
	if out := h.Drain(old); len(out) != 0 {
		t.Fatalf("replaced session received queued Activate: %+v", out)
	}
}

func TestHubRevocationRefreshAndResyncRecoverMissedPushes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "revocation-sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	authority := controlrev.NewAuthority(st)
	h := sync.NewHub(st, []string{"sync/v1"})
	h.SetRevocations(authority)

	session := h.Connect("group-a", "dp-1")
	hello, err := h.Handle(ctx, session, syncv1.ControlMessage{
		Hello: &syncv1.Hello{SyncVersions: []string{"sync/v1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hello) != 2 || hello[0].HelloAck == nil || hello[1].Snapshot == nil {
		t.Fatalf("hello responses = %+v", hello)
	}
	generation := hello[0].HelloAck.SessionGeneration

	// No publisher is attached: this revocation is intentionally a missed push.
	if _, err := authority.Revoke(ctx, controlrev.Request{
		RequestID:    "req-1",
		ReleaseGroup: "group-a",
		Kind:         controlrev.KindCredential,
		VersionID:    "default/upstream@v1",
	}); err != nil {
		t.Fatal(err)
	}

	refresh, err := h.Handle(ctx, session, syncv1.ControlMessage{Refresh: &syncv1.Refresh{
		RefreshID:         "refresh-1",
		Scope:             syncv1.StreamScope{Kind: syncv1.StreamRevocations, ReleaseGroup: "group-a"},
		Version:           "0",
		SessionGeneration: generation,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(refresh) != 1 || refresh[0].RefreshResult == nil {
		t.Fatalf("refresh response = %+v", refresh)
	}
	result := refresh[0].RefreshResult
	if result.Version != "1" || result.Digest != syncv1.Digest(result.Snapshot) {
		t.Fatalf("refresh result = %+v", result)
	}
	var snapshot syncv1.RevocationSnapshot
	if err := json.Unmarshal(result.Snapshot, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Watermark != 1 || len(snapshot.Records) != 1 {
		t.Fatalf("refreshed snapshot = %+v", snapshot)
	}

	stale, err := h.Handle(ctx, session, syncv1.ControlMessage{Refresh: &syncv1.Refresh{
		RefreshID:         "refresh-2",
		Scope:             syncv1.StreamScope{Kind: syncv1.StreamRevocations, ReleaseGroup: "group-a"},
		Version:           "2",
		SessionGeneration: generation,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 1 || stale[0].Nack == nil || stale[0].Nack.Reason != "stale_watermark" {
		t.Fatalf("stale refresh response = %+v", stale)
	}

	resync, err := h.Handle(ctx, session, syncv1.ControlMessage{Resync: &syncv1.Resync{
		Scope:             syncv1.StreamScope{Kind: syncv1.StreamRevocations, ReleaseGroup: "group-a"},
		Reason:            "catch_up",
		SessionGeneration: "old-generation",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resync) != 1 || resync[0].Nack == nil || resync[0].Nack.Reason != "stale_session" {
		t.Fatalf("stale resync response = %+v", resync)
	}

	bound := h.BindSession("group-a", "dp-2", generation)
	authority.SetPublisher(h.PublishRevocations)
	if _, err := authority.Revoke(ctx, controlrev.Request{
		RequestID:    "req-2",
		ReleaseGroup: "group-a",
		Kind:         controlrev.KindPlugin,
		VersionID:    "default/plugin@v2",
	}); err != nil {
		t.Fatal(err)
	}
	pending := h.PendingMessages("group-a", "dp-2")
	if len(pending) != 1 || pending[0].Snapshot == nil ||
		pending[0].Snapshot.SessionGeneration != generation {
		t.Fatalf("ordinary push = %+v", pending)
	}
	h.UnbindSession("group-a", "dp-2")
	if bound == nil {
		t.Fatal("bound session handle is nil")
	}

	next, err := h.HandleRevocationMessage(ctx, "group-a", "dp-2", generation,
		syncv1.ControlMessage{Resync: &syncv1.Resync{
			Scope:             syncv1.StreamScope{Kind: syncv1.StreamRevocations, ReleaseGroup: "group-a"},
			Reason:            "takeover",
			SessionGeneration: generation,
		}})
	if err != nil {
		t.Fatal(err)
	}
	if len(next) != 1 || next[0].Snapshot == nil {
		t.Fatalf("explicit-generation resync = %+v", next)
	}
}
