package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
)

type coordinatorStub struct {
	snapshot release.Snapshot
}

func (c coordinatorStub) Snapshot() release.Snapshot {
	return c.snapshot
}

func TestHandleListReleasesFiltersNamespaces(t *testing.T) {
	t.Parallel()
	committed := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	plan := []byte(`{
		"revision":"candidate-1",
		"selectedDeclarations":[
			{"namespace":"default","kind":"pool","name":"openai","revision":"1"},
			{"namespace":"team-b","kind":"entry","name":"api","revision":"2"}
		]
	}`)
	st, err := sqlite.Open(t.TempDir() + "/releases.db")
	if err != nil {
		t.Fatal(err)
	}
	srv := admin.New(st, registry.New())
	srv.Coordinator = coordinatorStub{snapshot: release.Snapshot{
		ReleaseGroup: "local",
		Releases: map[string]release.ReleaseRecord{
			"rel-1": {
				ReleaseID: "rel-1", ReleaseGroup: "local",
				BaseRevision: "base-1", CandidateRevision: "candidate-1",
				PlanDigest: "sha256:abc", Status: release.StatusCommitted,
				Plan: plan, CommittedAt: &committed,
			},
		},
	}}
	srv.Tokens = map[string]admin.TokenGrant{
		"scoped": {
			Subject:       "scoped-user",
			Permissions:   map[string]bool{"releases.read": true, adminv1.PermissionPoolRead: true},
			Namespaces:    map[string]bool{"default": true},
			ReleaseGroups: map[string]bool{"local": true},
		},
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/admin/v1/releases?releaseGroup=local", nil)
	req.Header.Set("Authorization", "Bearer scoped")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Items []struct {
			ID         string `json:"id"`
			Selections []struct {
				Namespace string `json:"namespace"`
			} `json:"selections"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Items) != 1 {
		t.Fatalf("items = %#v", payload.Items)
	}
	if len(payload.Items[0].Selections) != 1 || payload.Items[0].Selections[0].Namespace != "default" {
		t.Fatalf("selections = %#v", payload.Items[0].Selections)
	}
}

func historySnapshot(records map[string]release.ReleaseRecord) coordinatorStub {
	return coordinatorStub{snapshot: release.Snapshot{ReleaseGroup: "local", Releases: records}}
}

func listReleases(t *testing.T, server *admin.Server, token, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/releases"+query, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res := httptest.NewRecorder()
	server.Handler().ServeHTTP(res, req)
	return res
}

func decodeReleaseHistory(t *testing.T, res *httptest.ResponseRecorder) adminv1.ReleaseHistoryList {
	t.Helper()
	var list adminv1.ReleaseHistoryList
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode release history (%s): %v", res.Body.String(), err)
	}
	return list
}

func TestHandleListReleasesPagesInDescendingOrder(t *testing.T) {
	t.Parallel()
	st, err := sqlite.Open(t.TempDir() + "/history.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	records := make(map[string]release.ReleaseRecord, 3)
	for i, id := range []string{"rel-old", "rel-new", "rel-mid"} {
		committed := time.Date(2026, 12, 12, 10, []int{0, 2, 1}[i], 0, 0, time.UTC)
		records[id] = release.ReleaseRecord{
			ReleaseID: id, ReleaseGroup: "local", Status: release.StatusCommitted,
			BaseRevision: "base-" + id, CandidateRevision: "candidate-" + id,
			PlanDigest: "sha256:" + id, CommittedAt: &committed,
		}
	}
	server := admin.New(st, registry.New())
	server.Coordinator = historySnapshot(records)

	seen := make([]string, 0, 3)
	cursor := ""
	for page := range 3 {
		query := "?releaseGroup=local&limit=1"
		if cursor != "" {
			query += "&cursor=" + cursor
		}
		res := listReleases(t, server, "test-token", query)
		if res.Code != http.StatusOK {
			t.Fatalf("page %d status = %d body=%s", page, res.Code, res.Body.String())
		}
		list := decodeReleaseHistory(t, res)
		if len(list.Items) != 1 || list.ReleaseGroup != "local" {
			t.Fatalf("page %d = %+v", page, list)
		}
		seen = append(seen, list.Items[0].ID)
		if page == 2 && list.NextCursor != "" {
			t.Fatalf("last page cursor = %q", list.NextCursor)
		}
		if page < 2 && list.NextCursor != list.Items[0].ID {
			t.Fatalf("page %d cursor = %q, want %q", page, list.NextCursor, list.Items[0].ID)
		}
		cursor = list.NextCursor
	}
	want := []string{"rel-new", "rel-mid", "rel-old"}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("release order = %v, want %v", seen, want)
	}
	if got := decodeReleaseHistory(t, listReleases(t, server, "test-token", "?releaseGroup=local&limit=0")); got.Items != nil {
		t.Errorf("invalid limit returned items: %+v", got)
	}
	if res := listReleases(t, server, "test-token", "?releaseGroup=local&limit=0"); res.Code != http.StatusBadRequest {
		t.Fatalf("invalid limit status = %d body=%s", res.Code, res.Body.String())
	}
}

func TestHandleListReleasesCapsLimitAt100(t *testing.T) {
	t.Parallel()
	st, err := sqlite.Open(t.TempDir() + "/history-cap.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	records := make(map[string]release.ReleaseRecord, 105)
	for i := range 105 {
		id := fmt.Sprintf("rel-%03d", i)
		committed := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second)
		records[id] = release.ReleaseRecord{
			ReleaseID: id, ReleaseGroup: "local", Status: release.StatusCommitted,
			CandidateRevision: "candidate-" + id, CommittedAt: &committed,
		}
	}
	server := admin.New(st, registry.New())
	server.Coordinator = historySnapshot(records)
	res := listReleases(t, server, "test-token", "?releaseGroup=local&limit=1000")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	list := decodeReleaseHistory(t, res)
	if len(list.Items) != 100 {
		t.Fatalf("items = %d, want the documented 100-item cap", len(list.Items))
	}
	if list.NextCursor == "" {
		t.Fatal("capped page must expose a nextCursor")
	}
	if list.Items[0].ID != "rel-104" || list.Items[99].ID != "rel-005" || list.NextCursor != list.Items[99].ID {
		t.Fatalf("unexpected cap ordering: first=%s last=%s cursor=%s",
			list.Items[0].ID, list.Items[99].ID, list.NextCursor)
	}
}

func TestHandleListReleasesDeniesForeignReleaseGroup(t *testing.T) {
	t.Parallel()
	st, err := sqlite.Open(t.TempDir() + "/history-scope.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	server := admin.New(st, registry.New())
	server.Coordinator = historySnapshot(map[string]release.ReleaseRecord{})
	server.Tokens = map[string]admin.TokenGrant{
		"scoped": {
			Subject:       "scoped-user",
			Permissions:   map[string]bool{adminv1.PermissionReleaseRead: true},
			ReleaseGroups: map[string]bool{"local": true},
		},
	}
	if res := listReleases(t, server, "scoped", "?releaseGroup=remote"); res.Code != http.StatusForbidden {
		t.Fatalf("foreign release group status = %d body=%s", res.Code, res.Body.String())
	}
	if res := listReleases(t, server, "scoped", "?releaseGroup=local"); res.Code != http.StatusOK {
		t.Fatalf("authorized release group status = %d body=%s", res.Code, res.Body.String())
	}
}

func TestHandleListReleasesRequiresCoordinator(t *testing.T) {
	t.Parallel()
	st, err := sqlite.Open(t.TempDir() + "/history-missing.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	server := admin.New(st, registry.New())
	res := listReleases(t, server, "test-token", "?releaseGroup=local")
	if res.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", res.Code, res.Body.String())
	}
	var apiErr adminv1.APIError
	if err := json.Unmarshal(res.Body.Bytes(), &apiErr); err != nil || apiErr.Code != adminv1.ErrorUnavailable {
		t.Fatalf("coordinator error = %s (%v)", res.Body.String(), err)
	}
}
