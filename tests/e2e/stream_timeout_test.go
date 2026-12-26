package e2e_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/app"
)

func TestConfiguredStreamOutlivesLegacyTimeout(t *testing.T) {
	const legacyBudget = 350 * time.Millisecond
	release := make(chan struct{})
	streamUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"first-frame"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
			_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"final-frame"}}]}`+"\n\ndata: [DONE]\n\n")
		}
	}))
	t.Cleanup(streamUpstream.Close)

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
			// Keep stream waits off the short write budget under race-instrumented runs.
			StreamIdleTimeout: time.Minute, FirstContentTimeout: time.Minute,
		})
	}()
	client := &http.Client{Timeout: 5 * time.Second}
	waitHTTP(t, client, process.adminURL+"/healthz")
	waitHTTP(t, client, process.dataURL+"/healthz")
	revisions := putStreamTimeoutDeclarations(t, client, process.adminURL, streamUpstream.URL)
	released := publishStreamTimeoutPlan(t, client, process.adminURL, "stream-timeout", "", revisions)
	waitAdmitted(t, client, process.adminURL, released.CandidateRevision)

	stream := beginStream(t, client, process.dataURL)
	stream.readUntil(t, "first-frame")
	timer := time.NewTimer(2 * legacyBudget)
	defer timer.Stop()
	<-timer.C
	close(release)
	body := string(stream.finish(t))
	if !strings.Contains(body, "final-frame") || !strings.Contains(body, "[DONE]") {
		t.Fatalf("stream truncated after the legacy timeout: %q", body)
	}
}
