package logobs_test

import (
	"context"
	"sync"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/logobs"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type blockingSink struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockingSink) Write(context.Context, plugin.Event) error {
	s.once.Do(func() { close(s.started) })
	<-s.release
	return nil
}

func TestConsumeEventsAcceptsBatch(t *testing.T) {
	t.Parallel()

	inst, err := logobs.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	obs := inst.(plugin.Observer)

	ack, err := obs.ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{
			{ID: "1", Type: "test"},
			{ID: "2", Type: "test"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ack.Accepted != 2 || ack.Dropped != 0 {
		t.Fatalf("ack: %+v", ack)
	}

	type acceptedCounter interface {
		AcceptedCount() int64
	}
	c, ok := inst.(acceptedCounter)
	if !ok {
		t.Fatal("missing AcceptedCount")
	}
	if c.AcceptedCount() != 2 {
		t.Fatalf("accepted count: got %d want 2", c.AcceptedCount())
	}
}

func TestCongestionDropsWithoutReturningAnError(t *testing.T) {
	t.Parallel()

	sink := &blockingSink{started: make(chan struct{}), release: make(chan struct{})}
	inst, err := (logobs.Factory{Sink: sink}).Create(context.Background(), []byte(`{"queueSize":1}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		close(sink.release)
		_ = inst.Close(context.Background())
	})
	observer := inst.(plugin.Observer)

	if _, err := observer.ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{ID: "active"}},
	}); err != nil {
		t.Fatal(err)
	}
	<-sink.started
	if _, err := observer.ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{ID: "queued"}},
	}); err != nil {
		t.Fatal(err)
	}
	ack, err := observer.ConsumeEvents(context.Background(), plugin.EventBatch{
		Events: []plugin.Event{{ID: "dropped"}},
	})
	if err != nil {
		t.Fatalf("observer congestion must not fail the request path: %v", err)
	}
	if ack.Accepted != 0 || ack.Dropped != 1 {
		t.Fatalf("ack = %+v", ack)
	}
}
