package cli_test

import (
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/cli"
)

func TestClassifyReleaseDistinguishesCommittedAndNotConverged(t *testing.T) {
	t.Parallel()

	committed := cli.ClassifyRelease(adminv1.Release{
		ID: "rel-1", ReleaseGroup: "default", BaseRevision: "base-1",
		CandidateRevision: "cand-1", State: "Committed",
		Members: []adminv1.ReleaseMemberStatus{
			{InstanceID: "dp-a", AppliedRevision: "cand-1"},
			{InstanceID: "dp-b", AppliedRevision: "old"},
		},
	})
	if committed.Outcome != cli.OutcomeCommitted {
		t.Fatalf("committed outcome = %q", committed.Outcome)
	}

	warming := cli.ClassifyRelease(adminv1.Release{
		ID: "rel-1", ReleaseGroup: "default", State: "Warming",
	})
	if warming.Outcome != cli.OutcomeNotConverged {
		t.Fatalf("warming outcome = %q", warming.Outcome)
	}

	converged := cli.ClassifyRelease(adminv1.Release{
		ID: "rel-1", ReleaseGroup: "default", State: "Converged",
	})
	if converged.Outcome != cli.OutcomeConverged {
		t.Fatalf("converged outcome = %q", converged.Outcome)
	}
}
