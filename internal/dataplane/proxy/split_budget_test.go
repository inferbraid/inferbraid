package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
)

type stalledWriter struct {
	net.Conn
	header http.Header
}

func (w stalledWriter) Header() http.Header { return w.header }
func (w stalledWriter) WriteHeader(int)     {}
func (w stalledWriter) Flush()              {}

func TestSplitStalledWrite(t *testing.T) {
	for _, early := range []bool{false, true} {
		name := "no-progress"
		if early {
			name = "earlier-proof"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				left, right := net.Pipe()
				defer left.Close()
				defer right.Close()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var err error
				done := make(chan struct{})
				handler := WithWriteBudget(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					defer BindAttemptWrites(ctx, w)()
					w.Header().Set("Content-Type", "text/event-stream")
					_, err = w.Write([]byte("data: frame\n\n"))
				}), 5*time.Second)
				go func() {
					defer close(done)
					handler.ServeHTTP(stalledWriter{left, make(http.Header)}, httptest.NewRequestWithContext(ctx, "GET", "/", nil))
				}()
				synctest.Wait()
				limit := 5 * time.Second
				if early {
					limit = 2700 * time.Millisecond
				}
				time.Sleep(limit - time.Nanosecond)
				select {
				case <-done:
					t.Fatal("write returned before cutoff")
				default:
				}
				time.Sleep(time.Nanosecond)
				if early {
					cancel()
				}
				synctest.Wait()
				select {
				case <-done:
					if !errors.Is(err, os.ErrDeadlineExceeded) {
						t.Fatalf("write error %v", err)
					}
				default:
					t.Fatal("write still blocked")
				}
			})
		})
	}
}

func TestSplitPendingSSELimit(t *testing.T) {
	ctx := attempt.WithSendWindow(t.Context(), time.Second, func() bool { return true })
	resp := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(": waiting\n\ndata: x\n\n"))}
	defer resp.Body.Close()
	committed, err := copySSE(ctx, httptest.NewRecorder(), resp, AttemptOptions{MaxFrameBytes: 16}, time.Time{})
	if err == nil || committed {
		t.Fatalf("combined pending frames exceeded limit: committed=%v err=%v", committed, err)
	}
}
