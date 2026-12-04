// Package status evaluates and writes InferBraid CRD declaration conditions.
package status

import (
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Condition types mirrored onto DeclarationStatus.conditions.
const (
	ConditionAccepted   = "Accepted"
	ConditionProgrammed = "Programmed"
	ConditionDegraded   = "Degraded"
)

// Stable reason codes for status write-back. Keep them machine-stable.
const (
	ReasonAccepted             = "Accepted"
	ReasonSyncPending          = "SyncPending"
	ReasonDependenciesNotReady = "DependenciesNotReady"
	ReasonReleasePending       = "ReleasePending"
	ReasonReleaseCommitted     = "ReleaseCommitted"
	ReasonPartialApply         = "PartialApply"
	ReasonEmptyGroupCommit     = "EmptyGroupCommit"
	ReasonStaleGeneration      = "StaleGeneration"
	ReasonProgrammed           = "Programmed"
	ReasonAdminUnavailable     = "AdminUnavailable"
	ReasonSyncFailed           = "SyncFailed"
	ReasonReleaseFailed        = "ReleaseFailed"
	ReasonTimeout              = "Timeout"
	ReasonSecretScopeDenied    = "SecretScopeDenied"
	ReasonDiscoveryNotReady    = "DiscoveryNotReady"
)

// Facts are the authoritative inputs used to decide condition truth.
// observedGeneration advances only when these facts refer to the watched
// object generation; callers must not invent progress from older releases.
type Facts struct {
	ObjectGeneration int64
	// Accepted is true once the control plane accepted the mirrored declaration
	// for this object generation (Admin write succeeded with matching source).
	Accepted bool
	// AdminRevision is the concurrency token returned for the accepted mirror.
	AdminRevision string
	// TargetGeneration is the declaration generation the active release aims to apply.
	TargetGeneration int64
	// ReleaseID is the stable publish identity recorded for this generation.
	ReleaseID    string
	ReleaseState string
	// AdmittedMembers is the count of release-group members allowed to take traffic.
	AdmittedMembers int
	// AppliedMembers is how many admitted members report AppliedRevision matching
	// the candidate for this declaration generation.
	AppliedMembers int
	// EmptyGroupCommit is true when a release committed with zero admitted members.
	EmptyGroupCommit bool
	Degraded         bool
	DegradedReason   string
	DegradedMessage  string
	Now              time.Time
}

// Evaluation is the computed status projection for one object generation.
type Evaluation struct {
	ObservedGeneration int64
	AdminRevision      string
	Conditions         []metav1.Condition
	Programmed         bool
}

// Evaluate builds Accepted / Programmed / Degraded from authoritative facts.
//
// Programmed=True only when the target group has at least one admitted traffic
// member and every admitted member has applied the declaration generation.
// Partial apply, empty-group commit, and stale-generation facts never look
// programmed.
func Evaluate(facts Facts) Evaluation {
	now := facts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}

	eval := Evaluation{
		AdminRevision: facts.AdminRevision,
	}

	acceptedStatus := metav1.ConditionFalse
	acceptedReason := ReasonSyncPending
	acceptedMessage := "declaration has not been accepted by Admin"
	if facts.Accepted {
		acceptedStatus = metav1.ConditionTrue
		acceptedReason = ReasonAccepted
		acceptedMessage = "declaration accepted by Admin"
		// Acceptance is a fact for this object generation.
		eval.ObservedGeneration = facts.ObjectGeneration
	}

	programmedStatus := metav1.ConditionFalse
	programmedReason := ReasonReleasePending
	programmedMessage := "declaration generation is not programmed on admitted members"
	programmed := false

	switch {
	case !facts.Accepted:
		programmedReason = ReasonSyncPending
		programmedMessage = "waiting for Admin acceptance before programming"
	case facts.TargetGeneration != 0 && facts.TargetGeneration < facts.ObjectGeneration:
		programmedReason = ReasonStaleGeneration
		programmedMessage = "release facts refer to a stale declaration generation"
	case facts.TargetGeneration != 0 && facts.TargetGeneration > facts.ObjectGeneration:
		// Should not happen in normal flow; treat as not programmed for this object.
		programmedReason = ReasonStaleGeneration
		programmedMessage = "release facts refer to a newer declaration generation"
	case facts.EmptyGroupCommit:
		programmedReason = ReasonEmptyGroupCommit
		programmedMessage = "release committed with an empty admitted member set"
	case facts.AdmittedMembers == 0:
		programmedReason = ReasonReleasePending
		programmedMessage = "target release group has no admitted traffic members"
	case facts.AppliedMembers < facts.AdmittedMembers:
		programmedReason = ReasonPartialApply
		programmedMessage = "not all admitted members have applied this declaration generation"
	case facts.AppliedMembers == facts.AdmittedMembers && facts.AdmittedMembers > 0 &&
		facts.TargetGeneration == facts.ObjectGeneration:
		programmed = true
		programmedStatus = metav1.ConditionTrue
		programmedReason = ReasonProgrammed
		programmedMessage = "all admitted members applied this declaration generation"
		eval.ObservedGeneration = facts.ObjectGeneration
	}

	degradedStatus := metav1.ConditionFalse
	degradedReason := ReasonAccepted
	degradedMessage := "no degradation"
	if facts.Degraded {
		degradedStatus = metav1.ConditionTrue
		degradedReason = facts.DegradedReason
		if degradedReason == "" {
			degradedReason = ReasonSyncFailed
		}
		degradedMessage = facts.DegradedMessage
		if degradedMessage == "" {
			degradedMessage = "reconcile degraded"
		}
	}

	eval.Programmed = programmed
	eval.Conditions = []metav1.Condition{
		newCondition(ConditionAccepted, acceptedStatus, acceptedReason, acceptedMessage, facts.ObjectGeneration, now),
		newCondition(ConditionProgrammed, programmedStatus, programmedReason, programmedMessage, facts.ObjectGeneration, now),
		newCondition(ConditionDegraded, degradedStatus, degradedReason, degradedMessage, facts.ObjectGeneration, now),
	}
	return eval
}

// MergeConditions replaces same-typed conditions while preserving
// lastTransitionTime when status/reason/message are unchanged.
func MergeConditions(existing, next []metav1.Condition, now time.Time) []metav1.Condition {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	index := make(map[string]metav1.Condition, len(existing))
	for _, condition := range existing {
		index[condition.Type] = condition
	}
	merged := make([]metav1.Condition, 0, len(next))
	for _, condition := range next {
		if previous, ok := index[condition.Type]; ok &&
			previous.Status == condition.Status &&
			previous.Reason == condition.Reason &&
			previous.Message == condition.Message &&
			previous.ObservedGeneration == condition.ObservedGeneration {
			condition.LastTransitionTime = previous.LastTransitionTime
		} else if condition.LastTransitionTime.IsZero() {
			condition.LastTransitionTime = metav1.NewTime(now)
		}
		merged = append(merged, condition)
		delete(index, condition.Type)
	}
	return merged
}

func newCondition(
	condType string,
	status metav1.ConditionStatus,
	reason, message string,
	observedGeneration int64,
	now time.Time,
) metav1.Condition {
	return metav1.Condition{
		Type:               condType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: observedGeneration,
		LastTransitionTime: metav1.NewTime(now),
	}
}
