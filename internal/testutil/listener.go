package testutil

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

// HeldListener reserves a loopback :0 address and serves on that same socket.
type HeldListener struct {
	net.Listener
	once sync.Once
}

// NewLoopbackListener reserves an IPv4 loopback address until Serve or cleanup.
func NewLoopbackListener(t testing.TB) *HeldListener {
	t.Helper()
	var config net.ListenConfig
	listener, err := config.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on loopback: %v", err)
	}
	held := &HeldListener{Listener: listener}
	t.Cleanup(func() { _ = held.Close() })
	return held
}

// URL returns the listener's HTTP base URL.
func (l *HeldListener) URL() string {
	return "http://" + l.Addr().String()
}

// Serve starts server on the already-held listener and registers cleanup.
func (l *HeldListener) Serve(t testing.TB, server *http.Server) {
	t.Helper()
	l.once.Do(func() {
		done := make(chan error, 1)
		go func() {
			err := server.Serve(l.Listener)
			if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
				err = nil
			}
			done <- err
		}()
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			// Serve can return before Shutdown finishes waiting for active handlers.
			if err := server.Shutdown(ctx); errors.Is(err, context.DeadlineExceeded) {
				if err := server.Close(); err != nil {
					t.Errorf("force-close server on %s: %v", l.Addr(), err)
				}
			}
			if err := <-done; err != nil {
				t.Errorf("serve on %s: %v", l.Addr(), err)
			}
		})
	})
}
