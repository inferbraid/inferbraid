package controller

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/operator/internal/status"
)

// ReleaseBatch gathers related declaration generations that must be ready
// before an explicit publish is requested. Event arrival order is ignored.
type ReleaseBatch struct {
	ReleaseGroup string
	BaseRevision string
	RequestID    string
	Selections   []adminv1.ResourceSelection
}

// ReleaseRecord stores the stable publish identity for a source generation.
type ReleaseRecord struct {
	SourceUID        string
	SourceGeneration int64
	ReleaseGroup     string
	BaseRevision     string
	ReleaseID        string
	RequestID        string
	CandidateRev     string
	State            string
}

// ReleaseTracker remembers in-flight and completed releases by source UID.
type ReleaseTracker struct {
	mu      sync.Mutex
	byUID   map[string]ReleaseRecord
	byReqID map[string]ReleaseRecord
}

func newReleaseTracker() *ReleaseTracker {
	return &ReleaseTracker{
		byUID:   map[string]ReleaseRecord{},
		byReqID: map[string]ReleaseRecord{},
	}
}

func (t *ReleaseTracker) remember(record ReleaseRecord) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.byUID[record.SourceUID] = record
	if record.RequestID != "" {
		t.byReqID[record.RequestID] = record
	}
}

func (t *ReleaseTracker) bySource(uid string) (ReleaseRecord, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	record, ok := t.byUID[uid]
	return record, ok
}

func (t *ReleaseTracker) byRequest(requestID string) (ReleaseRecord, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	record, ok := t.byReqID[requestID]
	return record, ok
}

// PublishOnce creates an idempotent release for an explicit ready batch.
// If the Admin response is lost after acceptance, GetRelease / request-id
// tracking recovers the original stable release ID instead of creating a
// duplicate publish.
func (r *Reconciler) PublishOnce(ctx context.Context, batch ReleaseBatch) (adminv1.Release, error) {
	if batch.RequestID == "" {
		return adminv1.Release{}, fmt.Errorf("release request id is required")
	}
	if batch.ReleaseGroup == "" {
		batch.ReleaseGroup = adminv1.DefaultReleaseGroup
	}
	if len(batch.Selections) == 0 {
		return adminv1.Release{}, fmt.Errorf("release batch requires explicit selections")
	}
	sort.SliceStable(batch.Selections, func(i, j int) bool {
		left := batch.Selections[i]
		right := batch.Selections[j]
		return left.Kind+left.Name+left.Revision < right.Kind+right.Name+right.Revision
	})

	if record, ok := r.releases.byRequest(batch.RequestID); ok && record.ReleaseID != "" {
		release, err := r.Admin.GetRelease(ctx, record.ReleaseID)
		if err == nil {
			r.releases.remember(recordFromRelease(record.SourceUID, record.SourceGeneration, release))
			return release, nil
		}
		if !isNotFound(err) {
			return adminv1.Release{}, err
		}
	}

	release, err := r.Admin.CreateRelease(ctx, adminv1.ReleaseRequest{
		RequestID:    batch.RequestID,
		ReleaseGroup: batch.ReleaseGroup,
		BaseRevision: batch.BaseRevision,
		Selections:   append([]adminv1.ResourceSelection(nil), batch.Selections...),
	})
	if err != nil {
		// Lost response / duplicate request: recover by request metadata when
		// CreateRelease is idempotent on RequestID and returns the original.
		if existing, ok := r.releases.byRequest(batch.RequestID); ok && existing.ReleaseID != "" {
			recovered, getErr := r.Admin.GetRelease(ctx, existing.ReleaseID)
			if getErr == nil {
				return recovered, nil
			}
		}
		return adminv1.Release{}, err
	}
	record := ReleaseRecord{
		ReleaseGroup: batch.ReleaseGroup,
		BaseRevision: batch.BaseRevision,
		ReleaseID:    release.ID,
		RequestID:    firstNonEmpty(release.RequestID, batch.RequestID),
		CandidateRev: release.CandidateRevision,
		State:        release.State,
	}
	r.releases.remember(record)
	return release, nil
}

// BindReleaseToSource attaches a release identity to a CRD source generation.
func (r *Reconciler) BindReleaseToSource(sourceUID string, generation int64, release adminv1.Release) {
	r.releases.remember(recordFromRelease(sourceUID, generation, release))
}

func recordFromRelease(sourceUID string, generation int64, release adminv1.Release) ReleaseRecord {
	return ReleaseRecord{
		SourceUID:        sourceUID,
		SourceGeneration: generation,
		ReleaseGroup:     release.ReleaseGroup,
		BaseRevision:     release.BaseRevision,
		ReleaseID:        release.ID,
		RequestID:        release.RequestID,
		CandidateRev:     release.CandidateRevision,
		State:            release.State,
	}
}

// ReleaseFacts converts Admin release progress into status facts. The release
// DTO does not distinguish admitted traffic members, so callers must add
// admission evidence from the current release-group view.
func ReleaseFacts(objectGeneration int64, accepted bool, adminRevision string, release adminv1.Release) status.Facts {
	facts := status.Facts{
		ObjectGeneration: objectGeneration,
		Accepted:         accepted,
		AdminRevision:    adminRevision,
		ReleaseID:        release.ID,
		ReleaseState:     release.State,
		TargetGeneration: objectGeneration,
	}
	if release.ID == "" {
		return facts
	}

	switch release.State {
	case "Failed", "Superseded":
		facts.Degraded = true
		facts.DegradedReason = status.ReasonReleaseFailed
		facts.DegradedMessage = "release terminated without convergence"
	}
	return facts
}

// BatchRequestID builds a stable request id from source UIDs and generations.
func BatchRequestID(releaseGroup string, refs []ObjectRef) string {
	parts := make([]string, 0, len(refs))
	for _, ref := range refs {
		parts = append(parts, fmt.Sprintf("%s:%s:%s:%d", ref.Kind, ref.UID, ref.Name, ref.Generation))
	}
	sort.Strings(parts)
	return "crd-batch:" + releaseGroup + ":" + strings.Join(parts, ",")
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
