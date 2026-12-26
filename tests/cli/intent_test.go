package cli_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/cli"
)

func TestLostCreateResponseUsesGroupAndKey(t *testing.T) {
	var submits, lookups, details atomic.Int32
	release := adminv1.Release{ID: "r1", RequestID: "key + 1", ReleaseGroup: "local", PlanDigest: "d", State: "Converged"}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /admin/v1/releases/preview", func(w http.ResponseWriter, r *http.Request) {
		var in adminv1.PreviewRequest
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.RequestID != release.RequestID {
			t.Error("missing preview key")
		}
		writeJSON(w, 200, map[string]any{"previewRef": "ref", "plan": map[string]string{"digest": "d"}})
	})
	mux.HandleFunc("POST /admin/v1/releases", func(w http.ResponseWriter, r *http.Request) {
		submits.Add(1)
		var in adminv1.ReleaseRequest
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.RequestID != release.RequestID || in.PreviewRef != "ref" {
			t.Error("unbound submission")
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("{"))
	})
	mux.HandleFunc("GET /admin/v1/release-requests", func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)
		if r.URL.Query().Get("requestId") != release.RequestID || r.URL.Query().Get("releaseGroup") != "local" {
			t.Error("incorrect request identity")
		}
		writeJSON(w, 200, release)
	})
	mux.HandleFunc("GET /admin/v1/releases/r1", func(w http.ResponseWriter, _ *http.Request) {
		details.Add(1)
		writeJSON(w, 200, release)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	got := mustCLI(t, srv.URL).Publish(t.Context(), cli.PublishOptions{ReleaseID: release.RequestID, ReleaseGroup: "local"})
	if got.ReleaseID != "r1" || got.Outcome != cli.OutcomeConverged || submits.Load() != 1 || lookups.Load() != 1 || details.Load() != 1 {
		t.Fatalf("uncertain publication: %+v", got)
	}
}
