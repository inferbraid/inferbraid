package testutil

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestHeldListenerCancelsActiveRequestAfterShutdownTimeout(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	canceled := make(chan error, 1)
	server := &http.Server{
		Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			close(started)
			<-r.Context().Done()
			canceled <- r.Context().Err()
		}),
		ReadHeaderTimeout: time.Second,
	}
	t.Cleanup(func() { _ = server.Close() })

	// Keep the client alive past the subtest so its cleanup cannot cancel the request.
	clientCtx := t.Context()
	if !t.Run("serve", func(t *testing.T) {
		listener := NewLoopbackListener(t)
		listener.Serve(t, server)
		req, err := http.NewRequestWithContext(clientCtx, http.MethodGet, listener.URL(), nil)
		if err != nil {
			t.Fatal(err)
		}
		requestDone := make(chan error, 1)
		go func() {
			resp, err := http.DefaultClient.Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			requestDone <- err
		}()
		select {
		case <-started:
		case err := <-requestDone:
			t.Fatalf("request completed before entering the handler: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("request did not enter the handler")
		}
	}) {
		return
	}

	select {
	case err := <-canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("request context error = %v, want context cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("listener cleanup left the active request context uncanceled")
	}
}
