package cli_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/inferbraid/inferbraid/internal/cli"
)

func TestPublishConflictNeedsIntentProof(t *testing.T) {
	var lookups, other atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/admin/v1/releases/preview":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"code":"conflict","status":409,"message":"release request rejected"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/release-requests" && r.URL.Query().Get("intentDigest") != "":
			lookups.Add(1)
			// An older server ignores the intent comparison and returns a valid
			// release for the same key, even if the selection was different.
			_, _ = io.WriteString(w, `{"id":"original","requestId":"key","releaseGroup":"g","candidateRevision":"r","planDigest":"d","state":"Converged"}`)
		default:
			other.Add(1)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	c, err := cli.New(cli.Config{Endpoint: server.URL, HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	got := c.Publish(t.Context(), cli.PublishOptions{ReleaseID: "key", ReleaseGroup: "g"})
	if got.Outcome != cli.OutcomeConflict || got.Revision != "" || got.State != "" || lookups.Load() != 1 || other.Load() != 0 {
		t.Fatalf("unverified conflict recovery: %+v lookups=%d other=%d", got, lookups.Load(), other.Load())
	}
}
