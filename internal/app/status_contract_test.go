package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
)

func TestSplitAdminReleaseGroupStatusContract(t *testing.T) {
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "status.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	const group = "split-status"
	runtime := &controlPlaneRuntime{store: st, group: group, serviceID: "test-cp", adminToken: "fake-token"}
	handler := cpAdminHandler(http.NotFoundHandler(), runtime, declarationVersions{store: st})
	check := func(revision string, converged bool) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/v1/status", nil)
		req.Header.Set("Authorization", "Bearer "+runtime.adminToken)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		var status struct {
			adminv1.Status
			ServiceIdentity   string `json:"serviceIdentity"`
			ReleaseGroup      string `json:"releaseGroup"`
			CommittedRevision string `json:"committedRevision"`
			Converged         bool   `json:"converged"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		if res.Code != http.StatusOK || len(status.ReleaseGroups) != 1 {
			t.Fatalf("split Admin status = %d, %s", res.Code, res.Body)
		}
		want := adminv1.ReleaseGroupStatus{ReleaseGroup: group, DesiredRevision: revision, Converged: converged}
		if status.ReleaseGroups[0] != want || status.ServiceIdentity != runtime.serviceID ||
			status.ReleaseGroup != group || status.CommittedRevision != revision || status.Converged != converged {
			t.Fatalf("status = %+v, want live group status %+v and preserved legacy fields", status, want)
		}
	}
	check("", false)
	coordinator, err := release.OpenCoordinator(t.Context(), group, st, []string{"sync/v1"})
	if err != nil {
		t.Fatal(err)
	}
	record, err := coordinator.BeginRelease(t.Context(), release.ReleaseRequest{
		ReleaseID: "test-release", CandidateRevision: "revision-1", PlanDigest: "test-digest",
		WarmDeadline: time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != release.StatusConverged {
		t.Fatalf("release status = %s, want Converged for the empty gate", record.Status)
	}
	check(record.CandidateRevision, true)
}

func TestReleaseMetricsHandlerReportsConvergence(t *testing.T) {
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	const group = "split-metrics"
	runtime := &controlPlaneRuntime{store: st, group: group, serviceID: "test-cp"}
	handler := releaseMetricsHandler(runtime)
	check := func(converged, unconverged string) {
		t.Helper()
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("metrics status = %d, %s", res.Code, res.Body)
		}
		body := res.Body.String()
		for _, want := range []string{
			"inferbraid_release_converged " + converged,
			"inferbraid_release_unconverged " + unconverged,
			"inferbraid_release_unconverged_seconds 0.000",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("metrics body missing %q: %s", want, body)
			}
		}
	}
	check("0", "1")
	coordinator, err := release.OpenCoordinator(t.Context(), group, st, []string{"sync/v1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.BeginRelease(t.Context(), release.ReleaseRequest{
		ReleaseID: "metrics-release", CandidateRevision: "revision-1", PlanDigest: "metrics-digest",
		WarmDeadline: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	check("1", "0")
}
