package signals_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type fakeCollector struct {
	batches []plugin.SignalBatch
	err     error
	calls   int
	lastIn  plugin.CollectSignalsInput
	lastCtx plugin.CallContext
}

func (f *fakeCollector) CollectSignals(_ context.Context, call plugin.CallContext, in plugin.CollectSignalsInput) (plugin.SignalBatch, error) {
	f.calls++
	f.lastIn = in
	f.lastCtx = call
	if f.err != nil {
		return plugin.SignalBatch{}, f.err
	}
	index := f.calls - 1
	if index >= len(f.batches) {
		return plugin.SignalBatch{}, nil
	}
	return f.batches[index], nil
}

func TestSchedulerWritesIntoSharedStoreWithSourceAndGeneration(t *testing.T) {
	t.Parallel()
	now := time.Unix(10_000, 0)
	clock := testutil.NewVirtualClock(now)
	store := signals.NewStore(clock)
	collector := &fakeCollector{batches: []plugin.SignalBatch{
		{
			Cursor: "c1",
			Signals: []plugin.Signal{
				{
					EndpointID: "ep-1", Generation: "g2", Name: signals.SignalLoadRunningRequests,
					Source: signals.SourceVLLMProm, Value: 3,
					SampledAt: now, ExpiresAt: now.Add(time.Minute),
				},
				{
					EndpointID: "ep-1", Generation: "g1", Name: signals.SignalLoadRunningRequests,
					Source: signals.SourceVLLMProm, Value: 99,
					SampledAt: now, ExpiresAt: now.Add(time.Minute),
				},
			},
		},
	}}
	scheduler, err := signals.NewScheduler(store, collector, signals.SchedulerConfig{
		MountID: "metrics", PoolID: "pool-1", Clock: clock,
		Endpoints: func() []plugin.Candidate { return []plugin.Candidate{{ID: "ep-1", Generation: "g2"}} },
	})
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := scheduler.CollectOnce(context.Background())
	if err != nil || accepted != 2 {
		t.Fatalf("CollectOnce = %d, %v", accepted, err)
	}
	if got, ok := store.Fresh("ep-1", "g2", signals.SignalLoadRunningRequests, signals.SourceVLLMProm); !ok || got.Value != 3 {
		t.Fatalf("fresh signal = %#v, %v", got, ok)
	}
	if _, ok := store.Fresh("ep-1", "g1", signals.SignalLoadRunningRequests, signals.SourceVLLMProm); !ok {
		t.Fatal("old generation must remain independently stored")
	}
	if collector.lastIn.Cursor != "" || collector.lastIn.PoolID != "pool-1" || collector.lastIn.Limit <= 0 {
		t.Fatalf("collector input = %#v", collector.lastIn)
	}
	if collector.lastCtx.MountID != "metrics" || collector.lastCtx.Deadline.IsZero() {
		t.Fatalf("collector call context = %#v", collector.lastCtx)
	}
	if scheduler.Cursor() != "c1" {
		t.Fatalf("cursor = %q", scheduler.Cursor())
	}

	collector.batches = append(collector.batches, plugin.SignalBatch{
		Cursor: "c2",
		Signals: []plugin.Signal{{
			EndpointID: "ep-1", Generation: "g2", Name: signals.SignalLoadRunningRequests,
			Source: signals.SourceVLLMProm, Value: 8, SampledAt: now,
			ExpiresAt: now.Add(-time.Second),
		}},
	})
	clock.Advance(2 * time.Second)
	if _, err := scheduler.CollectOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, ok := store.Fresh("ep-1", "g2", signals.SignalLoadRunningRequests, signals.SourceVLLMProm); !ok || got.Value != 3 {
		t.Fatalf("late sample replaced a valid signal: %#v, %v", got, ok)
	}
	_, rejected := store.Stats()
	if rejected == 0 {
		t.Fatal("late sample was not counted as rejected")
	}
}

func TestCollectorFailureDoesNotBlockOrAdvanceCursor(t *testing.T) {
	t.Parallel()
	store := signals.NewStore(nil)
	collector := &fakeCollector{err: errors.New("scrape down")}
	scheduler, err := signals.NewScheduler(store, collector, signals.SchedulerConfig{
		MountID: "metrics", PoolID: "pool-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scheduler.CollectOnce(context.Background()); err == nil {
		t.Fatal("collector failure must be reported to the scheduler")
	}
	if _, err := scheduler.CollectOnce(context.Background()); err == nil {
		t.Fatal("second collect must still return promptly")
	}
	rounds, _, failures, _ := scheduler.Stats()
	if rounds != 2 || failures != 2 || collector.calls != 2 {
		t.Fatalf("stats = rounds:%d failures:%d calls:%d", rounds, failures, collector.calls)
	}
}
