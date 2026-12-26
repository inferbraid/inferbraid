package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

func newReleaseDetailServer(t *testing.T, coordinator any) *admin.Server {
	t.Helper()
	st, err := sqlite.Open(t.TempDir() + "/release-detail.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	server := admin.New(st, registry.New())
	server.ReleaseSubmitter = &releaseSubmitterStub{release: adminv1.Release{
		ID: "rel-1", RequestID: "req-1", ReleaseGroup: "local",
		BaseRevision: "base-1", CandidateRevision: "candidate-1",
		PlanDigest: "sha256:abc", State: "Committed",
	}}
	server.Coordinator = coordinator
	server.Tokens = map[string]admin.TokenGrant{
		"full": {
			Subject:     "full",
			Permissions: map[string]bool{adminv1.PermissionReleaseRead: true, adminv1.PermissionPoolRead: true, adminv1.PermissionEntryRead: true},
		},
		"scoped": {
			Subject:       "scoped",
			Permissions:   map[string]bool{adminv1.PermissionReleaseRead: true, adminv1.PermissionPoolRead: true, adminv1.PermissionEntryRead: true},
			Namespaces:    map[string]bool{"default": true},
			ReleaseGroups: map[string]bool{"local": true},
		},
	}
	return server
}

func getReleaseDetail(t *testing.T, server *admin.Server, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/releases/rel-1", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	return res
}

func TestHandleGetReleaseProjectsCommittedHistoryAndSelections(t *testing.T) {
	t.Parallel()
	committed := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	eventAt := time.Date(2026, 12, 12, 9, 59, 0, 0, time.UTC)
	const plan = `{"revision":"candidate-1","selectedDeclarations":[` +
		`{"namespace":"default","kind":"pool","name":"openai","revision":"1"},` +
		`{"namespace":"team-b","kind":"entry","name":"api","revision":"2"}]}`
	server := newReleaseDetailServer(t, coordinatorStub{snapshot: release.Snapshot{
		ReleaseGroup: "local",
		Releases: map[string]release.ReleaseRecord{
			"rel-1": {
				ReleaseID: "rel-1", ReleaseGroup: "local",
				CandidateRevision: "candidate-1", PlanDigest: "sha256:abc",
				Status: release.StatusCommitted, Plan: []byte(plan), CommittedAt: &committed,
				History: []release.StatusEvent{
					{Status: release.StatusWarming, At: eventAt},
					{Status: release.StatusCommitted, At: committed, Reason: "gate satisfied"},
				},
			},
			"rel-other": {ReleaseID: "rel-other", ReleaseGroup: "local", Plan: []byte(plan)},
		},
	}})

	res := getReleaseDetail(t, server, "full")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	var detail adminv1.Release
	if err := json.Unmarshal(res.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.ID != "rel-1" || detail.State != "Committed" || detail.PlanDigest != "sha256:abc" {
		t.Fatalf("original release fields changed: %+v", detail)
	}
	if detail.CommittedAt != committed.Format(time.RFC3339) {
		t.Fatalf("committedAt = %q", detail.CommittedAt)
	}
	if len(detail.History) != 2 || detail.History[0].Status != "Warming" ||
		detail.History[0].At != eventAt.Format(time.RFC3339Nano) ||
		detail.History[1].Reason != "" {
		t.Fatalf("history = %+v", detail.History)
	}
	if len(detail.Selections) != 2 {
		t.Fatalf("selections = %+v", detail.Selections)
	}
	if strings.Contains(res.Body.String(), "selectedDeclarations") || strings.Contains(res.Body.String(), `"plan"`) {
		t.Fatalf("release detail echoed plan bytes: %s", res.Body.String())
	}
	if strings.Contains(res.Body.String(), "rel-other") {
		t.Fatalf("release detail leaked another release: %s", res.Body.String())
	}

	scoped := getReleaseDetail(t, server, "scoped")
	if scoped.Code != http.StatusOK {
		t.Fatalf("scoped status = %d body=%s", scoped.Code, scoped.Body.String())
	}
	var scopedDetail adminv1.Release
	if err := json.Unmarshal(scoped.Body.Bytes(), &scopedDetail); err != nil {
		t.Fatal(err)
	}
	if len(scopedDetail.Selections) != 1 || scopedDetail.Selections[0].Namespace != "default" {
		t.Fatalf("namespace-scoped selections = %+v", scopedDetail.Selections)
	}
	if scopedDetail.CommittedAt == "" || len(scopedDetail.History) != 2 {
		t.Fatalf("scoped detail lost non-namespace fields: %+v", scopedDetail)
	}
}

func TestHandleGetReleaseWithoutCoordinatorKeepsExistingBehavior(t *testing.T) {
	t.Parallel()
	server := newReleaseDetailServer(t, nil)
	res := getReleaseDetail(t, server, "full")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	var detail adminv1.Release
	if err := json.Unmarshal(res.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.ID != "rel-1" || detail.CommittedAt != "" || detail.History != nil || detail.Selections != nil {
		t.Fatalf("missing coordinator changed the response: %+v", detail)
	}
	if strings.Contains(res.Body.String(), "committedAt") || strings.Contains(res.Body.String(), "history") {
		t.Fatalf("missing coordinator added detail fields: %s", res.Body.String())
	}
}

func TestRestrictedDetailRequiresVisibleEvidence(t *testing.T) {
	for _, plan := range []string{"", "{}", `{"selectedDeclarations":[{"namespace":"hidden","name":"private-marker"}]}`} {
		s := newReleaseDetailServer(t, historySnapshot(map[string]release.ReleaseRecord{"rel-1": {ReleaseGroup: "local", Plan: []byte(plan)}}))
		res := getReleaseDetail(t, s, "scoped")
		if res.Code != 403 || strings.Contains(res.Body.String(), "candidate-1") {
			t.Fatal(res.Code, res.Body.String())
		}
	}
}

func TestPublishPermissionCannotRestoreHistory(t *testing.T) {
	s := admin.New(openStore(t), registry.New())
	submitter := &releaseSubmitterStub{}
	s.ReleaseSubmitter = submitter
	s.Tokens["writer"] = admin.TokenGrant{Subject: "writer", Permissions: map[string]bool{adminv1.PermissionReleaseCreate: true}, Namespaces: map[string]bool{"a": true}, ReleaseGroups: map[string]bool{"default": true}}
	const path = "/admin/v1/namespaces/a/entries/same"
	rev := putRevision(t, s.Handler(), path, adminv1.EntrySpec{})
	if res := requestJSON(t, s.Handler(), "PUT", path, "test-token", rev, adminv1.EntrySpec{Host: "new.example.test"}); res.Code != 200 {
		t.Fatal(res.Code)
	}
	for _, ns := range []string{"a", "b"} {
		req := adminv1.ReleaseRequest{RequestID: "restore", Selections: []adminv1.ResourceSelection{{Namespace: ns, Kind: "entry", Name: "same", Revision: rev}}}
		if res := requestJSON(t, s.Handler(), "POST", "/admin/v1/releases", "writer", "", req); res.Code != 403 || submitter.calls != 0 {
			t.Fatal(res.Code, submitter.calls)
		}
	}
}
