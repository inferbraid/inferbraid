package release

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
)

func TestPlanVersionHelloRejectsNoCommonVersion(t *testing.T) {
	c := NewCoordinator("default", nil, nil)
	member := planVersionHello(t, c, "legacy", nil)
	for _, advertised := range [][]string{{"plan/v2"}, {""}, {" plan/v1 "}} {
		ack, nack, err := c.HandleHello(t.Context(), syncv1.Hello{
			InstanceID: "legacy", SyncVersions: []string{"sync/v1"}, PlanVersions: advertised,
		})
		if err != nil || nack == nil || nack.Reason != "no_common_plan_version" || ack.SessionGeneration != "" {
			t.Fatalf("Hello %q = %+v, %+v, %v", advertised, ack, nack, err)
		}
		if got := c.Snapshot().Members["legacy"].SessionGeneration; got != member {
			t.Fatalf("incompatible Hello replaced the existing session: %q", got)
		}
	}
}

func TestPlanVersionReleaseRejectsUnrecognizedPayload(t *testing.T) {
	c := NewCoordinator("default", nil, nil)
	req := planVersionRelease("one", "", planv1.SchemaVersion)
	for _, payload := range []string{
		`{"schemaVersion":"plan/v2"}`, `{"revision":"one"}`, `null`, `{`,
	} {
		req.Plan = []byte(payload)
		if _, err := c.BeginRelease(t.Context(), req); err == nil {
			t.Fatalf("accepted plan bytes %q", payload)
		}
		if len(c.Snapshot().Releases) != 0 {
			t.Fatal("invalid plan changed release state")
		}
	}
	req.Plan = nil
	if _, err := c.BeginRelease(t.Context(), req); err != nil {
		t.Fatalf("payload-free legacy release: %v", err)
	}
}

func planVersionHello(t *testing.T, c *Coordinator, id string, versions []string) string {
	t.Helper()
	ack, nack, err := c.HandleHello(t.Context(), syncv1.Hello{
		InstanceID: id, SyncVersions: []string{"sync/v1"}, PlanVersions: versions,
	})
	if err != nil || nack != nil || ack.SessionGeneration == "" {
		t.Fatalf("Hello for %q = %+v, %+v, %v", id, ack, nack, err)
	}
	return ack.SessionGeneration
}

func planVersionRelease(revision, base, schema string) ReleaseRequest {
	return ReleaseRequest{
		ReleaseID: revision, CandidateRevision: revision, BaseRevision: base, PlanDigest: "digest-" + revision,
		Plan: []byte(`{"schemaVersion":"` + schema + `"}`), WarmDeadline: time.Now().Add(time.Minute),
	}
}

func admitPlanVersionMember(t *testing.T, c *Coordinator, id, session string, req ReleaseRequest) string {
	t.Helper()
	revision := syncv1.Applied{Revision: req.CandidateRevision, PlanDigest: req.PlanDigest, SessionGeneration: session}
	if nack, err := c.HandleAppliedForSession(t.Context(), id, revision); nack != nil || err != nil {
		t.Fatalf("apply for %q = %+v, %v", id, nack, err)
	}
	grant, nack, err := c.HandleRequestAdmissionForSession(t.Context(), id, syncv1.RequestAdmission(revision))
	if err != nil || nack != nil || grant == nil {
		t.Fatalf("admission for %q = %+v, %+v, %v", id, grant, nack, err)
	}
	return grant.AdmissionGeneration
}

func TestPlanVersionSessionNormalizationAndLegacyRestore(t *testing.T) {
	c := NewCoordinator("default", nil, nil)
	planVersionHello(t, c, "legacy", nil)
	session := planVersionHello(t, c, "explicit", []string{"plan/v9", planv1.SchemaVersion, "plan/v9", ""})
	member := c.Snapshot().Members["explicit"]
	if member.SessionGeneration != session || !slices.Equal(member.PlanVersions, []string{planv1.SchemaVersion, "plan/v9"}) {
		t.Fatalf("explicit member = %+v", member)
	}
	member.PlanVersions[0] = "changed"
	if got := c.Snapshot().Members["explicit"].PlanVersions[0]; got != planv1.SchemaVersion {
		t.Fatalf("snapshot mutation escaped: %q", got)
	}
	payload := []byte(`{"members":{"old":{"instanceId":"old","sessionGeneration":"1","state":"Pending"}}}`)
	state, err := decodeGroupState("default", payload)
	if err != nil {
		t.Fatal(err)
	}
	legacy := []string{planv1.SchemaVersion}
	if !slices.Equal(state.Members["old"].PlanVersions, legacy) || !slices.Equal(c.Snapshot().Members["legacy"].PlanVersions, legacy) {
		t.Fatal("legacy absence did not restore as plan/v1")
	}
}

func TestPlanVersionMixedGateAndReconnect(t *testing.T) {
	c := NewCoordinator("default", nil, nil)
	const future = "plan/v2" // A hypothetical version token, not a plan format.
	c.supportedPlanVersions = []string{planv1.SchemaVersion, future}
	first := planVersionRelease("one", "", planv1.SchemaVersion)
	if _, err := c.BeginRelease(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	old := planVersionHello(t, c, "old", nil)
	upgraded := planVersionHello(t, c, "upgraded", []string{planv1.SchemaVersion, future})
	lease := admitPlanVersionMember(t, c, "old", old, first)
	admitPlanVersionMember(t, c, "upgraded", upgraded, first)
	second := planVersionRelease("two", "one", future)
	var dispatches int
	c.SetDispatcher(func(string, []syncv1.ControlMessage) { dispatches++ })
	if _, err := c.BeginRelease(t.Context(), second); err == nil || !strings.Contains(err.Error(), `"old"`) {
		t.Fatalf("mixed gate accepted or did not identify old member: %v", err)
	}
	if dispatches != 0 || c.Snapshot().Warming != nil {
		t.Fatal("an incompatible candidate was dispatched or recorded")
	}

	planVersionHello(t, c, "old", []string{planv1.SchemaVersion, future})
	if _, err := c.BeginRelease(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	pending := planVersionHello(t, c, "pending", nil)
	if commands := c.CommandsForMember("pending"); len(commands) != 1 || commands[0].Prepare != nil || commands[0].Activate == nil {
		t.Fatalf("pending v1 member should receive only committed v1: %+v", commands)
	}
	forged := syncv1.Prepared{
		ReleaseID: second.ReleaseID, CandidateRevision: second.CandidateRevision,
		PlanDigest: second.PlanDigest, SessionGeneration: pending,
	}
	if nack, err := c.HandlePrepared(t.Context(), "pending", forged); err != nil || nack == nil || nack.Reason != "unsupported_plan_version" {
		t.Fatalf("unsupported Prepared accepted: %+v, %v", nack, err)
	}
	replacement := planVersionHello(t, c, "old", nil)
	snapshot := c.Snapshot()
	if snapshot.Releases[second.ReleaseID].Status != StatusFailed || snapshot.Warming != nil ||
		snapshot.CommittedRevision != first.CandidateRevision ||
		snapshot.Members["old"].AdmissionGeneration != lease || snapshot.Members["old"].SessionGeneration != replacement ||
		snapshot.Members["old"].State != MemberReady {
		t.Fatalf("replacement stranded the gate or revoked an existing lease: %+v", snapshot)
	}
}

func TestPlanVersionIncompatibleCommittedReconnect(t *testing.T) {
	c := NewCoordinator("default", nil, nil)
	const future = "plan/v2"
	c.supportedPlanVersions = []string{planv1.SchemaVersion, future}
	req := planVersionRelease("two", "", future)
	if _, err := c.BeginRelease(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	old := planVersionHello(t, c, "dp", []string{planv1.SchemaVersion, future})
	lease := admitPlanVersionMember(t, c, "dp", old, req)
	payload, err := json.Marshal(c.state)
	if err != nil {
		t.Fatal(err)
	}
	c.state, err = decodeGroupState("default", payload)
	if err != nil {
		t.Fatal(err)
	}
	ack, nack, err := c.HandleHello(t.Context(), syncv1.Hello{
		InstanceID: "dp", AppliedRevision: req.CandidateRevision, SyncVersions: []string{"sync/v1"},
	})
	if err != nil || nack != nil {
		t.Fatalf("legacy reconnect = %+v, %v", nack, err)
	}
	if commands := c.CommandsForMember("dp"); len(commands) != 0 {
		t.Fatalf("activation dispatched to incompatible member: %+v", commands)
	}
	revision := syncv1.Applied{Revision: req.CandidateRevision, PlanDigest: req.PlanDigest, SessionGeneration: ack.SessionGeneration}
	if nack, err := c.HandleAppliedForSession(t.Context(), "dp", revision); err != nil || nack == nil || nack.Reason != "unsupported_plan_version" {
		t.Fatalf("incompatible Apply accepted: %+v, %v", nack, err)
	}
	if grant, nack, err := c.HandleRequestAdmissionForSession(t.Context(), "dp", syncv1.RequestAdmission(revision)); err != nil || nack == nil || nack.Reason != "unsupported_plan_version" || grant != nil {
		t.Fatalf("incompatible admission accepted: %+v, %+v, %v", grant, nack, err)
	}
	if member := c.Snapshot().Members["dp"]; member.AdmissionGeneration != lease || member.AppliedRevision != req.CandidateRevision || !member.AwaitingApply || member.State != MemberReady {
		t.Fatalf("reconnect altered traffic-safety accounting: %+v", member)
	}
}

func TestPlanVersionCommitRechecksEveryGateMember(t *testing.T) {
	c := NewCoordinator("default", nil, nil)
	const future = "plan/v2"
	c.supportedPlanVersions = []string{planv1.SchemaVersion, future}
	first := planVersionRelease("one", "", planv1.SchemaVersion)
	if _, err := c.BeginRelease(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	s1 := planVersionHello(t, c, "first", []string{planv1.SchemaVersion, future})
	s2 := planVersionHello(t, c, "second", []string{planv1.SchemaVersion, future})
	a1 := admitPlanVersionMember(t, c, "first", s1, first)
	a2 := admitPlanVersionMember(t, c, "second", s2, first)
	candidate := planVersionRelease("two", "one", future)
	if _, err := c.BeginRelease(t.Context(), candidate); err != nil {
		t.Fatal(err)
	}
	prepared := syncv1.Prepared{
		ReleaseID: candidate.ReleaseID, CandidateRevision: candidate.CandidateRevision,
		PlanDigest: candidate.PlanDigest, AdmissionGeneration: a1, SessionGeneration: s1,
	}
	if nack, err := c.HandlePrepared(t.Context(), "first", prepared); err != nil || nack != nil {
		t.Fatalf("first Prepared = %+v, %v", nack, err)
	}
	// Simulate restoring a group whose persisted ACK disagrees with that
	// session's capabilities. The commit transaction must not rely on an
	// earlier dispatch or ACK check for the other member.
	c.state.Members["first"].PlanVersions = []string{planv1.SchemaVersion}
	prepared.AdmissionGeneration, prepared.SessionGeneration = a2, s2
	if nack, err := c.HandlePrepared(t.Context(), "second", prepared); err != nil || nack == nil ||
		nack.Stage != "commit" || nack.Reason != "unsupported_plan_version" {
		t.Fatalf("commit missed another gate member's incompatibility: %+v, %v", nack, err)
	}
	snapshot := c.Snapshot()
	if snapshot.CommittedRevision != first.CandidateRevision || snapshot.Releases[candidate.ReleaseID].Status != StatusFailed {
		t.Fatalf("incompatible commit changed desired revision or left release warming: %+v", snapshot)
	}
}
