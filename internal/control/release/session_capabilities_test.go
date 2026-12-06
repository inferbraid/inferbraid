package release

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	syncv1 "github.com/inferbraid/inferbraid/api/sync/v1"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
)

func TestPlanCapabilitiesMixedGateAndReconnect(t *testing.T) {
	c := NewCoordinator("default", nil, nil)
	first := capabilityRelease(t, "one", "", "alpha", "")
	if _, err := c.BeginRelease(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	old := capabilityHello(t, c, "old", "", []string{"alpha"})
	upgraded := capabilityHello(t, c, "upgraded", "", []string{"alpha@1", "beta@2", "extra@1"})
	lease := admitPlanVersionMember(t, c, "old", old, first)
	admitPlanVersionMember(t, c, "upgraded", upgraded, first)

	next := capabilityRelease(t, "two", "one", "alpha", "", planv1.CapabilityRequirement{Name: "beta", Version: "2"})
	if _, err := c.BeginRelease(t.Context(), next); err == nil ||
		!strings.Contains(err.Error(), `"old"`) || !strings.Contains(err.Error(), `"beta"`) {
		t.Fatalf("mixed gate accepted or did not identify the missing capability: %v", err)
	}
	if snap := c.Snapshot(); len(snap.Releases) != 1 || snap.Warming != nil {
		t.Fatal("an incompatible candidate was recorded")
	}

	second := capabilityHello(t, c, "old", "one", []string{"beta@2", "alpha"})
	if _, err := c.BeginRelease(t.Context(), next); err != nil {
		t.Fatalf("compatible but different inventories: %v", err)
	}
	pending := capabilityHello(t, c, "pending", "", []string{"alpha@3", "beta@1", "beta"})
	if messages := c.CommandsForSession("pending", pending); len(messages) != 1 || messages[0].Activate == nil {
		t.Fatalf("pending member should receive only the compatible committed plan: %+v", messages)
	}
	prepared := syncv1.Prepared{
		ReleaseID: next.ReleaseID, CandidateRevision: next.CandidateRevision,
		PlanDigest: next.PlanDigest, SessionGeneration: pending,
	}
	if nack, err := c.HandlePrepared(t.Context(), "pending", prepared); err != nil || nack == nil ||
		nack.Reason != "unsupported_plan_capability" {
		t.Fatalf("incompatible Prepared = %+v, %v", nack, err)
	}
	prepared.SessionGeneration, prepared.AdmissionGeneration = second, lease
	if nack, err := c.HandlePrepared(t.Context(), "old", prepared); err != nil || nack != nil {
		t.Fatalf("compatible Prepared = %+v, %v", nack, err)
	}

	replacement := capabilityHello(t, c, "old", "one", []string{"alpha", "beta@1"})
	if messages := c.CommandsForSession("old", second); len(messages) != 0 {
		t.Fatalf("replaced session received commands: %+v", messages)
	}
	snap := c.Snapshot()
	release := snap.Releases[next.ReleaseID]
	member := snap.Members["old"]
	if release.Status != StatusFailed || release.FailureReason != "unsupported_plan_capability" || snap.Warming != nil ||
		snap.CommittedRevision != "one" || member.AdmissionGeneration != lease || member.AdmissionRevision != "one" ||
		member.SessionGeneration != replacement || member.State != MemberReady || member.AwaitingApply {
		t.Fatalf("replacement stranded the gate or revoked an existing lease: %+v, %+v", release, member)
	}
}

func TestPlanCapabilitiesPersistAcrossTakeoverAndReplacement(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "capabilities.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	cp := NewCoordinator("default", st, nil)
	first := capabilityRelease(t, "one", "", "alpha", "1")
	if _, err := cp.BeginRelease(ctx, first); err != nil {
		t.Fatal(err)
	}
	advertised := []string{"beta@1", "alpha@1", "alpha", "alpha@1", "", " alpha@1", "alpha@", "alpha@1@2", "*@1"}
	old := capabilityHello(t, cp, "dp", "", advertised)
	advertised[0] = "changed"
	lease := admitPlanVersionMember(t, cp, "dp", old, first)

	next := capabilityRelease(t, "two", "one", "beta", "1")
	if _, err := cp.BeginRelease(ctx, next); err != nil {
		t.Fatal(err)
	}
	takeover, err := OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	member := takeover.Snapshot().Members["dp"]
	if got, want := member.Capabilities, []string{"alpha", "alpha@1", "beta@1"}; !slices.Equal(got, want) {
		t.Fatalf("restored capabilities = %v, want %v", got, want)
	}
	member.Capabilities[0] = "changed"
	if got := takeover.Snapshot().Members["dp"].Capabilities[0]; got != "alpha" {
		t.Fatalf("snapshot mutation escaped: %q", got)
	}
	messages := takeover.CommandsForSession("dp", old)
	if len(messages) != 1 || messages[0].Prepare == nil {
		t.Fatalf("compatible current session could not resume warming: %+v", messages)
	}
	p := messages[0].Prepare
	if nack, err := takeover.HandlePrepared(ctx, "dp", syncv1.Prepared{
		ReleaseID: p.ReleaseID, CandidateRevision: p.CandidateRevision, PlanDigest: p.PlanDigest,
		SessionGeneration: p.SessionGeneration, AdmissionGeneration: p.AdmissionGeneration,
	}); err != nil || nack != nil {
		t.Fatalf("restored session Prepared = %+v, %v", nack, err)
	}
	if snapshot := takeover.Snapshot(); snapshot.CommittedRevision != "two" {
		t.Fatalf("compatible gate did not commit after takeover: %+v", snapshot)
	}
	admitPlanVersionMember(t, takeover, "dp", old, next)

	for _, tt := range []struct {
		id         string
		applied    string
		advertised []string
	}{
		{id: "dp", applied: "two"},
		{id: "empty", advertised: []string{}},
		{id: "unversioned", advertised: []string{"beta"}},
		{id: "wrong-version", advertised: []string{"beta@2"}},
		{id: "wildcard", advertised: []string{"*@1"}},
	} {
		generation := capabilityHello(t, cp, tt.id, tt.applied, tt.advertised)
		if got := cp.CommandsForSession(tt.id, generation); len(got) != 0 {
			t.Fatalf("%s received incompatible desired plan: %+v", tt.id, got)
		}
		applied := syncv1.Applied{Revision: "two", PlanDigest: next.PlanDigest, SessionGeneration: generation}
		if nack, err := takeover.HandleAppliedForSession(ctx, tt.id, applied); err != nil || nack == nil ||
			nack.Reason != "unsupported_plan_capability" {
			t.Fatalf("%s incompatible Apply = %+v, %v", tt.id, nack, err)
		}
		if grant, nack, err := takeover.HandleRequestAdmissionForSession(ctx, tt.id, syncv1.RequestAdmission(applied)); err != nil ||
			nack == nil || nack.Reason != "unsupported_plan_capability" || grant != nil {
			t.Fatalf("%s incompatible admission = %+v, %+v, %v", tt.id, grant, nack, err)
		}
	}
	member = takeover.Snapshot().Members["dp"]
	if member.AdmissionGeneration != lease || member.AdmissionRevision != "two" || member.AppliedRevision != "two" ||
		!member.AwaitingApply || member.State != MemberReady || len(member.Capabilities) != 0 {
		t.Fatalf("replacement changed old traffic accounting or inherited claims: %+v", member)
	}
	restored, err := OpenCoordinator(ctx, "default", st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := restored.CommandsForSession("dp", member.SessionGeneration); len(got) != 0 {
		t.Fatalf("takeover restored an incompatible capability claim: %+v", got)
	}

	compatibleRestart := capabilityHello(t, restored, "dp", "", []string{"beta@1"})
	if messages := restored.CommandsForSession("dp", compatibleRestart); len(messages) != 1 || messages[0].Activate == nil {
		t.Fatalf("compatible restart did not get desired activation: %+v", messages)
	}
	if got := admitPlanVersionMember(t, restored, "dp", compatibleRestart, next); got != lease {
		t.Fatalf("compatible restart changed admission lease: %q vs %q", got, lease)
	}
}

func TestPlanCapabilitiesCommitRechecksEveryGateMember(t *testing.T) {
	c := NewCoordinator("default", nil, nil)
	first := planVersionRelease("one", "", planv1.SchemaVersion)
	if _, err := c.BeginRelease(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	s1 := capabilityHello(t, c, "first", "", []string{"beta@1"})
	s2 := capabilityHello(t, c, "second", "", []string{"beta@1"})
	a1 := admitPlanVersionMember(t, c, "first", s1, first)
	a2 := admitPlanVersionMember(t, c, "second", s2, first)
	next := capabilityRelease(t, "two", "one", "beta", "1")
	if _, err := c.BeginRelease(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	prepared := syncv1.Prepared{
		ReleaseID: next.ReleaseID, CandidateRevision: next.CandidateRevision,
		PlanDigest: next.PlanDigest, AdmissionGeneration: a1, SessionGeneration: s1,
	}
	if nack, err := c.HandlePrepared(t.Context(), "first", prepared); err != nil || nack != nil {
		t.Fatalf("first Prepared = %+v, %v", nack, err)
	}
	// A persisted ACK must not override absent evidence for its session.
	c.state.Members["first"].Capabilities = nil
	prepared.AdmissionGeneration, prepared.SessionGeneration = a2, s2
	if nack, err := c.HandlePrepared(t.Context(), "second", prepared); err != nil || nack == nil ||
		nack.Stage != "commit" || nack.Reason != "unsupported_plan_capability" {
		t.Fatalf("commit missed another gate member's incompatibility: %+v, %v", nack, err)
	}
	if snap := c.Snapshot(); snap.CommittedRevision != "one" || snap.Releases["two"].Status != StatusFailed {
		t.Fatalf("incompatible commit changed desired revision or left release warming: %+v", snap)
	}
}

func capabilityRelease(t *testing.T, revision, base, name, version string, extra ...planv1.CapabilityRequirement) ReleaseRequest {
	t.Helper()
	req := planVersionRelease(revision, base, planv1.SchemaVersion)
	payload, err := json.Marshal(planv1.Plan{
		SchemaVersion: planv1.SchemaVersion, Revision: revision,
		RequiredCapabilities: append([]planv1.CapabilityRequirement{{Name: name, Version: version}}, extra...),
	})
	if err != nil {
		t.Fatal(err)
	}
	req.Plan = payload
	return req
}

func capabilityHello(t *testing.T, c *Coordinator, id, applied string, advertised []string) string {
	t.Helper()
	ack, nack, err := c.HandleHello(t.Context(), syncv1.Hello{
		InstanceID: id, AppliedRevision: applied, SyncVersions: []string{"sync/v1"}, Capabilities: advertised,
	})
	if err != nil || nack != nil || ack.SessionGeneration == "" {
		t.Fatalf("Hello for %q = %+v, %+v, %v", id, ack, nack, err)
	}
	return ack.SessionGeneration
}
