package e2e_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/app"
)

func TestConfiguredStreamOutlivesLegacyTimeout(t *testing.T) {
	const legacyBudget = 350 * time.Millisecond
	release := make(chan struct{})
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = io.WriteString(w, "data: first-frame\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
			_, _ = io.WriteString(w, "data: final-frame\n\ndata: [DONE]\n\n")
		}
	}))
	t.Cleanup(upstream.Close)

	dbPath := filepath.Join(t.TempDir(), "stream.db")
	dataAddr, adminAddr := reserveAddress(t), reserveAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	process := &configuredProcess{
		cancel: cancel, errCh: make(chan error, 1),
		dataURL: "http://" + dataAddr, adminURL: "http://" + adminAddr,
	}
	t.Cleanup(func() { process.stop(t) })
	go func() {
		process.errCh <- app.Serve(ctx, app.ServeOptions{
			StoreDSN: "sqlite://" + dbPath, Listen: dataAddr, AdminListen: adminAddr,
			ReleaseGroup: "configured-e2e", AllowLoopback: true,
			WriteTimeout: legacyBudget, RequestTimeout: 5 * time.Second,
		})
	}()
	client := &http.Client{Timeout: 5 * time.Second}
	waitHTTP(t, client, process.adminURL+"/healthz")
	waitHTTP(t, client, process.dataURL+"/healthz")
	revisions := putConfiguredDeclarations(t, client, process.adminURL, upstream.URL, upstream.URL, upstream.URL)
	released := publishPlan(t, client, process.adminURL, "stream-timeout", "", revisions)
	waitAdmitted(t, client, process.adminURL, released.CandidateRevision)

	stream := beginStream(t, client, process.dataURL, configuredAPIKey)
	stream.readUntil(t, "first-frame")
	timer := time.NewTimer(2 * legacyBudget)
	defer timer.Stop()
	<-timer.C
	close(release)
	body := string(stream.finish(t))
	if !strings.Contains(body, "final-frame") || !strings.Contains(body, "[DONE]") {
		t.Fatalf("stream truncated after the legacy timeout: %q", body)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1", got)
	}
}
