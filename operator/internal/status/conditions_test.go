package status_test

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/inferbraid/inferbraid/operator/internal/status"
)

func TestEvaluateProgrammedRequiresFullAdmittedApply(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	facts := status.Facts{
		ObjectGeneration: 4,
		Accepted:         true,
		AdminRevision:    "rev-4",
		TargetGeneration: 4,
		ReleaseID:        "rel-1",
		ReleaseState:     "Converged",
		AdmittedMembers:  2,
		AppliedMembers:   2,
		Now:              now,
	}
	got := status.Evaluate(facts)
	if !got.Programmed || got.ObservedGeneration != 4 || got.AdminRevision != "rev-4" {
		t.Fatalf("Evaluate() = %#v", got)
	}
	assertCondition(t, got.Conditions, status.ConditionProgrammed, metav1.ConditionTrue, status.ReasonProgrammed)
	assertCondition(t, got.Conditions, status.ConditionAccepted, metav1.ConditionTrue, status.ReasonAccepted)
	assertCondition(t, got.Conditions, status.ConditionDegraded, metav1.ConditionFalse, status.ReasonAccepted)
}

func TestEvaluateRejectsPartialEmptyAndStale(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		facts  status.Facts
		reason string
	}{
		{
			name: "partial apply",
			facts: status.Facts{
				ObjectGeneration: 3, Accepted: true, TargetGeneration: 3,
				AdmittedMembers: 3, AppliedMembers: 1, Now: now,
			},
			reason: status.ReasonPartialApply,
		},
		{
			name: "empty group commit",
			facts: status.Facts{
				ObjectGeneration: 3, Accepted: true, TargetGeneration: 3,
				EmptyGroupCommit: true, Now: now,
			},
			reason: status.ReasonEmptyGroupCommit,
		},
		{
			name: "stale generation",
			facts: status.Facts{
				ObjectGeneration: 5, Accepted: true, TargetGeneration: 4,
				AdmittedMembers: 1, AppliedMembers: 1, Now: now,
			},
			reason: status.ReasonStaleGeneration,
		},
		{
			name: "no admitted members",
			facts: status.Facts{
				ObjectGeneration: 2, Accepted: true, TargetGeneration: 2,
				AdmittedMembers: 0, AppliedMembers: 0, Now: now,
			},
			reason: status.ReasonReleasePending,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := status.Evaluate(tc.facts)
			if got.Programmed {
				t.Fatalf("Programmed unexpectedly true: %#v", got)
			}
			assertCondition(t, got.Conditions, status.ConditionProgrammed, metav1.ConditionFalse, tc.reason)
		})
	}
}

func TestEvaluateDegradedUsesStableReason(t *testing.T) {
	got := status.Evaluate(status.Facts{
		ObjectGeneration: 1,
		Degraded:         true,
		DegradedReason:   status.ReasonTimeout,
		DegradedMessage:  "release wait timed out",
		Now:              time.Unix(1, 0).UTC(),
	})
	assertCondition(t, got.Conditions, status.ConditionDegraded, metav1.ConditionTrue, status.ReasonTimeout)
}

func TestMergeConditionsPreservesTransitionTime(t *testing.T) {
	first := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	second := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	existing := []metav1.Condition{{
		Type:               status.ConditionAccepted,
		Status:             metav1.ConditionTrue,
		Reason:             status.ReasonAccepted,
		Message:            "declaration accepted by Admin",
		ObservedGeneration: 1,
		LastTransitionTime: metav1.NewTime(first),
	}}
	next := []metav1.Condition{{
		Type:               status.ConditionAccepted,
		Status:             metav1.ConditionTrue,
		Reason:             status.ReasonAccepted,
		Message:            "declaration accepted by Admin",
		ObservedGeneration: 1,
		LastTransitionTime: metav1.NewTime(second),
	}}
	merged := status.MergeConditions(existing, next, second)
	if !merged[0].LastTransitionTime.Time.Equal(first) {
		t.Fatalf("LastTransitionTime = %v, want %v", merged[0].LastTransitionTime.Time, first)
	}
}

func assertCondition(
	t *testing.T,
	conditions []metav1.Condition,
	condType string,
	wantStatus metav1.ConditionStatus,
	wantReason string,
) {
	t.Helper()
	for _, condition := range conditions {
		if condition.Type != condType {
			continue
		}
		if condition.Status != wantStatus || condition.Reason != wantReason {
			t.Fatalf("%s status=%s reason=%s, want %s/%s",
				condType, condition.Status, condition.Reason, wantStatus, wantReason)
		}
		return
	}
	t.Fatalf("condition %s missing: %#v", condType, conditions)
}
