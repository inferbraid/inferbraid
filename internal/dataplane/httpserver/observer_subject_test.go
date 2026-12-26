package httpserver

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/telemetry"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type queuedRecorder struct {
	gate   <-chan struct{}
	events chan plugin.Event
}

func (*queuedRecorder) Close(context.Context) error { return nil }
func (r *queuedRecorder) ConsumeEvents(_ context.Context, b plugin.EventBatch) (plugin.EventAck, error) {
	<-r.gate
	r.events <- b.Events[0]
	return plugin.EventAck{Accepted: 1}, nil
}

// Fill a single shared host lane before releasing its workers. Both namespaces
// reuse caller names but have different counts and request IDs.
func TestObserverQueuedSubjectProjection(t *testing.T) {
	var holder plan.Holder
	holder.Store(planv1.Plan{Revision: "projection"})
	pin, _ := holder.PinForRequest()
	defer pin.Release()
	gate := make(chan struct{})
	host := &queuedRecorder{gate, make(chan plugin.Event, 32)}
	mount := &queuedRecorder{gate, make(chan plugin.Event, 32)}
	s := &Server{HostObservers: []plugin.Observer{host}}
	targets := []observerTarget{{id: "mount/shared", Observer: mount, hostSubject: "must-not-leak"}}
	var wg sync.WaitGroup
	counts := map[string]int{"alpha": 8, "beta": 12}
	want := make(map[string]string)
	for ns, n := range counts {
		for i := range n {
			want[fmt.Sprintf("%s/%d", ns, i)] = fmt.Sprintf("caller-%d", i%2)
		}
	}
	for ns, n := range counts {
		wg.Go(func() {
			for i := range n {
				subject := fmt.Sprintf("caller-%d", i%2)
				e := observerEvent{kind: requestCompleted, namespace: ns, entryID: "chat", requestID: fmt.Sprintf("%s/%d", ns, i), status: 200}
				s.emitHostObservers(pin, e, subject)
				s.emitObservers(pin, targets, e)
			}
		})
	}
	wg.Wait()
	close(gate)
	if err := s.WaitObservers(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(host.events) != 20 || len(mount.events) != 20 || s.ObserverAckStats().Accepted != 40 {
		t.Fatalf("stats=%+v", s.ObserverAckStats())
	}
	events := make([]plugin.Event, 0, 20)
	for range 20 {
		e := <-host.events
		if subject, ok := want[e.RequestID]; !ok || e.Payload["subject"] != subject {
			t.Fatalf("host delivery mismatch for %s", e.RequestID)
		}
		delete(want, e.RequestID)
		events = append(events, e)
		if _, ok := (<-mount.events).Payload["subject"]; ok {
			t.Fatal("entry observer received a subject")
		}
	}
	store, err := telemetry.OpenSQLite(telemetry.SQLiteOptions{Path: filepath.Join(t.TempDir(), "stats.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close(context.Background()) }()
	if err := (telemetry.BatchSink{Store: store}).WriteBatch(t.Context(), events); err != nil {
		t.Fatal(err)
	}
	for ns, n := range counts {
		stats, err := store.QueryCallerKeyStats(t.Context(), telemetry.CallerKeyStatsQuery{Namespace: ns, Window: "24h", Now: time.Now().Add(time.Second)})
		if err != nil || len(stats.Items) != 2 {
			t.Fatalf("%s: %+v %v", ns, stats, err)
		}
		for _, item := range stats.Items {
			if (item.Subject != "caller-0" && item.Subject != "caller-1") || item.Requests != int64(n/2) {
				t.Errorf("%s: %+v", ns, item)
			}
		}
	}
}
