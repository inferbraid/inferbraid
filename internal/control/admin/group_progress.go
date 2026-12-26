package admin

import (
	"context"
	"maps"
	"slices"

	"github.com/inferbraid/inferbraid/internal/control/release"
)

// MemberSummary counts the observations in one authoritative group snapshot.
type MemberSummary struct {
	Registered int `json:"registered"`
	Applied    int `json:"applied"`
	Admitted   int `json:"admitted"`
}

// GroupProgress shares the same revision and digest checks across status views.
func GroupProgress(s release.Snapshot) MemberSummary {
	progress := MemberSummary{Registered: len(s.Members)}
	for _, m := range s.Members {
		if s.CommittedRevision == "" || m.AwaitingApply || m.AppliedRevision != s.CommittedRevision || m.AppliedPlanDigest != s.CommittedPlanDigest {
			continue
		}
		progress.Applied++
		if m.State == release.MemberReady && m.AdmissionGeneration != "" && m.AdmissionRevision == s.CommittedRevision {
			progress.Admitted++
		}
	}
	return progress
}

// Other control-plane replicas can advance the group between local events.
func groupSnapshot(ctx context.Context, reader ReleaseCoordinatorSnapshot) (release.Snapshot, error) {
	if c, ok := reader.(*release.Coordinator); ok && c.Store != nil {
		current, err := release.OpenCoordinator(ctx, c.ReleaseGroup, c.Store, nil)
		if err != nil {
			return release.Snapshot{}, err
		}
		return current.Snapshot(), nil
	}
	return reader.Snapshot(), nil
}

// groupConvergence distinguishes observed divergence from missing evidence.
// A historical release can be Converged even with an empty gate.
func (s *Server) groupConvergence(snap release.Snapshot) (converged, known bool) {
	if snap.CommittedRevision == "" || snap.CommittedPlanDigest == "" || len(snap.Members) == 0 {
		return false, false
	}
	unknown := false
	for id, m := range snap.Members {
		if id == "" || m.InstanceID != id || m.SessionGeneration == "" || m.State == release.MemberUnknown {
			unknown = true
			continue
		}
		if m.State == release.MemberDraining || m.State == release.MemberPending || m.AwaitingApply {
			return false, true
		}
		if m.State != release.MemberReady || m.AppliedRevision == "" || m.AppliedPlanDigest == "" || m.AdmissionGeneration == "" || m.AdmissionRevision == "" {
			unknown = true
			continue
		}
		if m.AppliedRevision != snap.CommittedRevision || m.AppliedPlanDigest != snap.CommittedPlanDigest || m.AdmissionRevision != snap.CommittedRevision {
			return false, true
		}
	}
	if unknown || s.LiveAdmissions == nil || !s.LiveAdmissions(snap) {
		return false, false
	}
	return true, true
}

// AdmissionView excludes pre-upgrade grants without affecting durable gates,
// retained plans, or the evidence that a member applied a revision.
func AdmissionView(snapshot release.Snapshot, required string) release.Snapshot {
	if required == "" {
		return snapshot
	}
	snapshot.Members = maps.Clone(snapshot.Members)
	for id, m := range snapshot.Members {
		if !slices.Contains(m.Capabilities, required) {
			m.AdmissionRevision = ""
			snapshot.Members[id] = m
		}
	}
	return snapshot
}
