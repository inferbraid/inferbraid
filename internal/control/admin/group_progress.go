package admin

import (
	"context"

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
