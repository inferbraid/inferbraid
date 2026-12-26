package httpserver_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestObserverIsolation(t *testing.T) {
	runObserverIsolation(t, func(_ *testing.T, o plugin.Observer) plugin.Observer { return o })
}

func runObserverIsolation(t *testing.T, wrap func(*testing.T, plugin.Observer) plugin.Observer) {
	for _, order := range []string{"slow-first", "fast-first"} {
		t.Run(order, func(t *testing.T) {
			var calls, fast, host, slow atomic.Int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[]}`))
			}))
			defer up.Close()
			gate := make(chan struct{})
			block := observerFunc(func(context.Context, plugin.Event) { slow.Add(1); <-gate })
			quick := observerFunc(func(context.Context, plugin.Event) { fast.Add(1) })
			s := readinessServer(t, readinessOptions{upstream: up.URL, observer: wrap(t, block)})
			p, _ := s.Plan.Load()
			stage := p.Stages[1]
			for _, id := range []string{"second", "third"} {
				stage.MountID = id
				p.Stages = append(p.Stages, stage)
				s.Observers[id] = wrap(t, block)
			}
			if order == "fast-first" {
				s.Observers[p.Stages[1].MountID] = wrap(t, quick)
			} else {
				s.Observers["third"] = wrap(t, quick)
			}
			s.Plan.Store(p)
			s.HostObservers = []plugin.Observer{observerFunc(func(context.Context, plugin.Event) { host.Add(1) })}
			const n = 80
			for range n {
				r := httptest.NewRecorder()
				s.Handler().ServeHTTP(r, chatRequest())
				if r.Code != 200 {
					t.Errorf("status %d", r.Code)
					break
				}
				time.Sleep(time.Millisecond)
			}
			deadline := time.Now().Add(250 * time.Millisecond)
			for (fast.Load() != 2*n || host.Load() != n) && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if calls.Load() != n || fast.Load() != 2*n || host.Load() != n {
				t.Errorf("upstream=%d fast=%d host=%d slow=%d", calls.Load(), fast.Load(), host.Load(), slow.Load())
			}
			close(gate)
			waitForObserverDeliveries(t, s)
			stats := s.ObserverAckStats()
			if stats.Accepted+stats.Timeouts != 3*n+64 || stats.Accepted < 3*n || slow.Load() != 64 || s.DroppedObserverDeliveries() != 4*n-64 {
				t.Errorf("slow=%d stats=%+v", slow.Load(), s.ObserverAckStats())
			}
		})
	}
}
