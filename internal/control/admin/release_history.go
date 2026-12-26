package admin

import (
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
)

// ReleaseCoordinatorSnapshot is the narrow coordinator read boundary.
type ReleaseCoordinatorSnapshot interface {
	Snapshot() release.Snapshot
}

func (s *Server) handleListReleases(w http.ResponseWriter, r *http.Request) {
	releaseGroup := defaultReleaseGroup(r.URL.Query().Get("releaseGroup"))
	grant, ok := s.authorize(w, r, adminv1.PermissionReleaseRead, "", releaseGroup)
	if !ok {
		return
	}
	if grant.AllowCRDSource || len(grant.ReleaseGroups) != 0 && !grant.ReleaseGroups[releaseGroup] {
		writeAPIError(w, &adminv1.APIError{
			Code: adminv1.ErrorForbidden, Message: "permission or resource scope denied", Status: http.StatusForbidden,
		})
		return
	}
	reader, ok := s.Coordinator.(ReleaseCoordinatorSnapshot)
	if !ok {
		writeAPIError(w, unavailableError("release coordinator is not configured"))
		return
	}
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			writeAPIError(w, invalidArgumentError("limit must be a positive integer"))
			return
		}
		if parsed > 100 {
			parsed = 100
		}
		limit = parsed
	}
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	snapshot := reader.Snapshot()
	if snapshot.Error != "" {
		writeAPIError(w, unavailableError("release history unavailable"))
		return
	}
	if snapshot.ReleaseGroup != "" && snapshot.ReleaseGroup != releaseGroup {
		writeAPIError(w, notFoundError("release group"))
		return
	}
	snapshot.ReleaseGroup = releaseGroup
	items := releaseHistoryItems(snapshot, grant)
	sort.Slice(items, func(i, j int) bool {
		left, right := releaseHistoryTime(items[i].CommittedAt), releaseHistoryTime(items[j].CommittedAt)
		if !left.Equal(right) {
			return left.After(right)
		}
		return items[i].ID > items[j].ID
	})
	if cursor != "" {
		filtered := items[:0]
		skipping := true
		for _, item := range items {
			if skipping {
				if item.ID == cursor {
					skipping = false
				}
				continue
			}
			filtered = append(filtered, item)
		}
		items = filtered
	}
	nextCursor := ""
	if len(items) > limit {
		nextCursor = items[limit-1].ID
		items = items[:limit]
	}
	out := make([]adminv1.ReleaseHistoryItem, len(items))
	for i, item := range items {
		out[i] = adminv1.ReleaseHistoryItem{
			ID:                item.ID,
			RequestID:         item.RequestID,
			ReleaseGroup:      item.ReleaseGroup,
			BaseRevision:      item.BaseRevision,
			CandidateRevision: item.CandidateRevision,
			PlanDigest:        item.PlanDigest,
			State:             item.State,
			CommittedAt:       item.CommittedAtRFC,
			Selections:        item.Selections,
		}
	}
	writeJSON(w, http.StatusOK, adminv1.ReleaseHistoryList{
		ReleaseGroup: releaseGroup,
		Items:        out,
		NextCursor:   nextCursor,
	})
}

type releaseHistorySortable struct {
	ID                string
	RequestID         string
	ReleaseGroup      string
	BaseRevision      string
	CandidateRevision string
	PlanDigest        string
	State             string
	CommittedAt       string
	CommittedAtRFC    string
	Selections        []adminv1.ResourceSelection
}

func releaseHistoryItems(snapshot release.Snapshot, grant TokenGrant) []releaseHistorySortable {
	out := make([]releaseHistorySortable, 0, len(snapshot.Releases))
	for id, record := range snapshot.Releases {
		if record.ReleaseID != "" && record.ReleaseID != id || record.ReleaseGroup != "" && record.ReleaseGroup != snapshot.ReleaseGroup && snapshot.ReleaseGroup != "" {
			continue
		}
		selections, allowed := selectionsForGrant(record, grant)
		if !allowed {
			continue
		}
		committedAt := releaseHistoryCommittedAt(record)
		out = append(out, releaseHistorySortable{
			ID:                id,
			RequestID:         record.RequestID,
			ReleaseGroup:      firstNonEmpty(record.ReleaseGroup, snapshot.ReleaseGroup),
			BaseRevision:      record.BaseRevision,
			CandidateRevision: record.CandidateRevision,
			PlanDigest:        record.PlanDigest,
			State:             string(record.Status),
			CommittedAt:       committedAt,
			CommittedAtRFC:    formatCommittedAtRFC(committedAt),
			Selections:        selections,
		})
	}
	return out
}

func releaseHistoryCommittedAt(record release.ReleaseRecord) string {
	if record.CommittedAt != nil && !record.CommittedAt.IsZero() {
		return record.CommittedAt.UTC().Format(time.RFC3339Nano)
	}
	for _, event := range slices.Backward(record.History) {
		if !event.At.IsZero() {
			return event.At.UTC().Format(time.RFC3339Nano)
		}
	}
	return ""
}

func formatCommittedAtRFC(value string) string {
	if value == "" {
		return ""
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return value
	}
	return parsed.UTC().Format(time.RFC3339)
}

// releaseHistoryTime compares RFC3339Nano timestamps by instant, not by the
// varying number of fractional digits in their textual representation.
func releaseHistoryTime(value string) time.Time {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}

func selectionsForGrant(
	record release.ReleaseRecord,
	grant TokenGrant,
) ([]adminv1.ResourceSelection, bool) {
	// A namespace-restricted caller must not see release metadata whose plan
	// cannot prove that at least one selection falls inside its grant.
	if len(record.Plan) == 0 {
		return nil, len(grant.Namespaces) == 0
	}
	plan, err := planv1.DecodeJSON(record.Plan)
	if err != nil {
		return nil, len(grant.Namespaces) == 0
	}
	if plan.ReleaseGroup != "" && (record.ReleaseGroup != "" && record.ReleaseGroup != plan.ReleaseGroup || !grant.Allows(adminv1.PermissionReleaseRead, "", plan.ReleaseGroup)) {
		return nil, false
	}
	selections := make([]adminv1.ResourceSelection, 0, len(plan.SelectedDeclarations))
	for _, selected := range plan.SelectedDeclarations {
		namespace := normalizedNamespace(selected.Namespace)
		if !grant.Allows(releaseReads[selectionKey(adminv1.ResourceSelection(selected)).Kind], namespace, record.ReleaseGroup) {
			continue
		}
		selections = append(selections, adminv1.ResourceSelection{
			Namespace: namespace,
			Kind:      selected.Kind,
			Name:      selected.Name,
			Revision:  selected.Revision,
		})
	}
	if len(grant.Namespaces) != 0 && len(selections) == 0 {
		return nil, false
	}
	sort.Slice(selections, func(i, j int) bool {
		left, right := selections[i], selections[j]
		return left.Namespace+"\x00"+left.Kind+"\x00"+left.Name+"\x00"+left.Revision <
			right.Namespace+"\x00"+right.Kind+"\x00"+right.Name+"\x00"+right.Revision
	})
	return selections, true
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
