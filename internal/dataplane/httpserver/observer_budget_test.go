package httpserver

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/plan"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func BenchmarkObserverDisabled(b *testing.B) {
	var s Server
	var e observerEvent
	b.ReportAllocs()
	for b.Loop() {
		s.emitObservers(nil, nil, e)
		s.emitHostObservers(nil, e, "")
	}
}

type heldObserver struct {
	gate  chan struct{}
	calls atomic.Int64
}

func (*heldObserver) Close(context.Context) error { return nil }
func (o *heldObserver) ConsumeEvents(context.Context, plugin.EventBatch) (plugin.EventAck, error) {
	o.calls.Add(1)
	<-o.gate
	return plugin.EventAck{Accepted: 1}, nil
}

func TestObserverBudgetAcrossUnload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var s Server
		var h plan.Holder
		reclaimed := false
		h.StoreRuntime(planv1.Plan{Revision: "old"}, nil, func() { reclaimed = true })
		pin, _ := h.PinForRequest()
		o := &heldObserver{gate: make(chan struct{})}
		e := observerEvent{kind: requestCompleted}
		for prefix, limit := range map[string]int{"mount/": mountTargets, "host/": hostTargets} {
			for i := 0; i <= limit; i++ {
				target := observerTarget{id: fmt.Sprintf("%s%d", prefix, i), Observer: o}
				for range 33 {
					s.emitObservers(pin, []observerTarget{target}, e)
				}
			}
		}
		pin.Release()
		h.Clear()
		synctest.Wait()
		time.Sleep(observerTimeout + time.Second)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if !errors.Is(s.WaitObservers(ctx), context.Canceled) || reclaimed || o.calls.Load() != 64 || s.DroppedObserverDeliveries() != 82 {
			t.Fatalf("reclaimed=%v calls=%d stats=%+v", reclaimed, o.calls.Load(), s.ObserverAckStats())
		}
		close(o.gate)
		if err := s.WaitObservers(t.Context()); err != nil {
			t.Fatal(err)
		}
		stats := s.ObserverAckStats()
		if !reclaimed || stats.Timeouts != 64 || stats.Accepted != 448 || o.calls.Load() != 512 || len(s.observerDelivery.lanes) != 0 || s.observerDelivery.hosts != 0 {
			t.Fatalf("reclaimed=%v calls=%d stats=%+v", reclaimed, o.calls.Load(), stats)
		}
	})
}
