package manager

import (
	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/adminclient"
	"testing"
)

func TestAggregateAdmission(t *testing.T) {
	r := adminv1.Release{ReleaseGroup: "g", CandidateRevision: "r", PlanDigest: "d", State: "Committed"}
	for _, tc := range []struct {
		group, revision, digest string
		admitted, applied       int
		ok                      bool
	}{
		{"g", "r", "d", 2, 2, true}, {"other", "r", "d", 1, 1, false}, {"g", "old", "d", 1, 1, false}, {"g", "r", "other", 1, 1, false},
		{"g", "r", "d", 0, 0, false}, {"g", "r", "d", 2, 1, false}, {"g", "r", "d", 1, 2, false},
	} {
		f := releaseFacts(1, "draft", r, adminclient.ReleaseGroupView{Group: tc.group, CommittedRevision: tc.revision, CommittedDigest: tc.digest, Admission: adminv1.GroupAdmission{AdmittedMembers: tc.admitted, AppliedMembers: tc.applied}})
		if (f.AdmittedMembers > 0 && f.AdmittedMembers == f.AppliedMembers) != tc.ok {
			t.Errorf("wrong admission for %+v", tc)
		}
	}
}
