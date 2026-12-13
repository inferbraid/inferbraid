package telemetry_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/telemetry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestManifestConfigSchemaDefaults(t *testing.T) {
	t.Parallel()
	var schema struct {
		Type       string `json:"type"`
		Properties map[string]struct {
			Type    string `json:"type"`
			Default int    `json:"default"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte((telemetry.Factory{}).Manifest().ConfigSchema), &schema); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"queueSize": 4096, "batchSize": 128, "flushIntervalMs": 1000}
	for name, value := range want {
		if schema.Properties[name].Default != value {
			t.Errorf("%s default = %d, want %d", name, schema.Properties[name].Default, value)
		}
	}
}

type recordingSink struct {
	mu     sync.Mutex
	events []plugin.Event
	signal chan struct{}
}

func (s *recordingSink) WriteBatch(_ context.Context, events []plugin.Event) error {
	s.mu.Lock()
	s.events = append(s.events, events...)
	s.mu.Unlock()
	select {
	case s.signal <- struct{}{}:
	default:
	}
	return nil
}

func (s *recordingSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.events)
}

func TestTelemetryObserverFlushesPartialBatchOnInterval(t *testing.T) {
	t.Parallel()
	sink := &recordingSink{signal: make(chan struct{}, 1)}
	factory := telemetry.Factory{Sink: sink}
	instance, err := factory.Create(context.Background(), []byte(`{"flushIntervalMs":100,"batchSize":128}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = instance.Close(context.Background()) })
	observer := instance.(plugin.Observer)
	if _, err := observer.ConsumeEvents(context.Background(), plugin.EventBatch{Events: []plugin.Event{
		{Type: "request.completed", Payload: map[string]any{"event": "request.completed"}},
		{Type: "usage", Payload: map[string]any{"event": "usage"}},
	}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sink.signal:
	case <-time.After(3 * time.Second):
		t.Fatal("partial batch was not flushed on the configured interval")
	}
	if got := sink.count(); got != 1 {
		t.Fatalf("sunk events = %d, want only the terminal event", got)
	}
}
