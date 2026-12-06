package upgrade_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	"github.com/inferbraid/inferbraid/internal/dataplane/drain"
)

type dualDPFixture struct {
	oldCtrl *drain.Controller
	newCtrl *drain.Controller
	oldURL  string
	newURL  string
	ingress *drain.IngressSimulator
	client  *http.Client

	upstreamCalls atomic.Int64
}

func startDualDP(t *testing.T) *dualDPFixture {
	t.Helper()
	fx := &dualDPFixture{
		oldCtrl: drain.New(),
		newCtrl: drain.New(),
		ingress: drain.NewIngressSimulator("dp-old", "dp-new"),
	}

	oldHandler := fx.oldCtrl.Listener("data").Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fx.upstreamCalls.Add(1)
		switch r.URL.Path {
		case "/long":
			flusher, _ := w.(http.Flusher)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: old-long-1\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
			_, _ = io.WriteString(w, "data: old-long-2\n\n")
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "old-short")
		}
	}))
	newHandler := fx.newCtrl.Listener("data").Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fx.upstreamCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "new-short")
	}))

	fx.oldURL = startH2C(t, oldHandler)
	fx.newURL = startH2C(t, newHandler)
	fx.client = &http.Client{
		Transport: &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, network, addr)
			},
		},
		Timeout: 5 * time.Second,
	}
	return fx
}

func startH2C(t *testing.T, handler http.Handler) string {
	t.Helper()
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{
		Handler:           h2c.NewHandler(handler, &http2.Server{}),
		ReadHeaderTimeout: time.Second,
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
		_ = listener.Close()
	})
	return "http://" + listener.Addr().String()
}

func waitGroup(t *testing.T, wg *sync.WaitGroup, timeout time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatal("wait group timed out")
	}
}
