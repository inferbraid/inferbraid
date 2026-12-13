// Package telemetry implements the host-managed built-in request log observer.
package telemetry

import (
	"context"
	"encoding/json"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/obsutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const (
	defaultQueueSize       = 4096
	defaultBatchSize       = 128
	defaultFlushIntervalMs = 1000
)

// Factory registers telemetry@builtin for host wiring only.
type Factory struct {
	Sink obsutil.BatchSink
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:         "telemetry",
		Version:      "builtin",
		Category:     plugin.CategoryObserver,
		Runtime:      plugin.RuntimeBuiltin,
		Stages:       []string{plugin.StageConsumeEvents},
		ConfigSchema: `{"type":"object","additionalProperties":false,"properties":{"queueSize":{"type":"integer","minimum":1,"default":4096},"batchSize":{"type":"integer","minimum":1,"default":128},"flushIntervalMs":{"type":"integer","minimum":100,"default":1000}}}`,
		Labels: map[string]string{
			"displayName": "Built-in Request Telemetry",
			"description": "Host-managed redacted request log sink. Default off; enabled with --enable-telemetry.",
		},
	}
}

type observerConfig struct {
	QueueSize       int `json:"queueSize"`
	BatchSize       int `json:"batchSize"`
	FlushIntervalMs int `json:"flushIntervalMs"`
}

func parseObserverConfig(raw []byte) observerConfig {
	config := observerConfig{
		QueueSize: defaultQueueSize, BatchSize: defaultBatchSize, FlushIntervalMs: defaultFlushIntervalMs,
	}
	if len(raw) != 0 {
		var supplied observerConfig
		if err := json.Unmarshal(raw, &supplied); err == nil {
			if supplied.QueueSize > 0 {
				config.QueueSize = supplied.QueueSize
			}
			if supplied.BatchSize > 0 {
				config.BatchSize = supplied.BatchSize
			}
			if supplied.FlushIntervalMs > 0 {
				config.FlushIntervalMs = supplied.FlushIntervalMs
			}
		}
	}
	return config
}

type instance struct {
	queue *obsutil.Queue
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, config []byte) (plugin.Instance, error) {
	sink := f.Sink
	if sink == nil {
		sink = discardSink{}
	}
	settings := parseObserverConfig(config)
	queue := obsutil.StartQueue(obsutil.QueueOptions{
		BatchSink:     sink,
		QueueSize:     settings.QueueSize,
		BatchMax:      settings.BatchSize,
		FlushInterval: time.Duration(settings.FlushIntervalMs) * time.Millisecond,
	})
	return &instance{queue: queue}, nil
}

func (i *instance) Close(ctx context.Context) error {
	if i.queue != nil {
		return i.queue.Close(ctx)
	}
	return nil
}

func (i *instance) ConsumeEvents(_ context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	ack := plugin.EventAck{}
	if i.queue == nil {
		return ack, nil
	}
	terminal := make([]plugin.Event, 0, len(batch.Events))
	for _, event := range batch.Events {
		if event.Type == "request.completed" || event.Type == "request.failed" {
			terminal = append(terminal, event)
		}
	}
	if len(terminal) == 0 {
		return ack, nil
	}
	return i.queue.Enqueue(plugin.EventBatch{Events: terminal}), nil
}

type discardSink struct{}

func (discardSink) WriteBatch(context.Context, []plugin.Event) error { return nil }
