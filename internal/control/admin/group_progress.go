package admin

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strconv"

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

var receiptKey = []byte(rand.Text())

// The v1 Operator counts ready members with a nonempty admission generation.
// Provide a process-local opaque receipt only for an actual admission. Neither
// the response-local map keys nor receipts are usable for control operations.
func operatorProgress(s release.Snapshot) map[string]map[string]string {
	out := make(map[string]map[string]string, len(s.Members))
	for id, m := range s.Members {
		row := map[string]string{"state": string(m.State), "appliedRevision": m.AppliedRevision, "appliedPlanDigest": m.AppliedPlanDigest, "admissionRevision": m.AdmissionRevision}
		if m.AdmissionGeneration != "" && !m.AwaitingApply {
			mac := hmac.New(sha256.New, receiptKey)
			mac.Write([]byte(s.ReleaseGroup + "\x00" + id + "\x00" + m.AdmissionGeneration))
			row["admissionGeneration"] = "receipt-" + hex.EncodeToString(mac.Sum(nil))
		}
		out[strconv.Itoa(len(out))] = row
	}
	return out
}
