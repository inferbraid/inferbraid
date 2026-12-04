// Package logobs implements a foundation Observer that acknowledges event batches.
package logobs

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

const defaultQueueSize = 256

// Sink is the asynchronous log destination.
type Sink interface {
	Write(context.Context, plugin.Event) error
}

// Factory registers logobs@builtin.
type Factory struct {
	Sink Sink
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "logobs",
		Version:  "builtin",
		Category: plugin.CategoryObserver,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageConsumeEvents},
		ConfigSchema: `{
			"type":"object",
			"properties":{"queueSize":{"type":"integer","minimum":1}},
			"additionalProperties":false
		}`,
	}
}

type config struct {
	QueueSize int `json:"queueSize"`
}

type instance struct {
	accepted atomic.Int64
	dropped  atomic.Int64

	mu     sync.Mutex
	closed bool
	queue  chan plugin.Event
	sink   Sink
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{QueueSize: defaultQueueSize}
	if len(bytes.TrimSpace(raw)) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid log observer config", err)
		}
	}
	if cfg.QueueSize <= 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "observer queueSize must be positive")
	}
	sink := f.Sink
	if sink == nil {
		sink = discardSink{}
	}
	workerCtx, cancel := context.WithCancel(context.Background())
	i := &instance{
		queue:  make(chan plugin.Event, cfg.QueueSize),
		sink:   sink,
		ctx:    workerCtx,
		cancel: cancel,
	}
	i.wg.Add(1)
	go i.run()
	return i, nil
}

func (i *instance) Close(ctx context.Context) error {
	i.mu.Lock()
	if !i.closed {
		i.closed = true
		i.cancel()
		close(i.queue)
	}
	i.mu.Unlock()

	done := make(chan struct{})
	go func() {
		i.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return plugin.WrapError(plugin.KindTimeout, "observer_close_timeout", "wait for observer worker", ctx.Err())
	}
}

// ConsumeEvents enqueues without waiting for the sink. Congestion is reported
// as dropped observations and never returned as a request-path error.
func (i *instance) ConsumeEvents(_ context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	ack := plugin.EventAck{}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.closed {
		ack.Dropped = len(batch.Events)
		i.dropped.Add(int64(ack.Dropped))
		return ack, nil
	}
	for _, event := range batch.Events {
		select {
		case i.queue <- event:
			ack.Accepted++
		default:
			ack.Dropped++
		}
	}
	i.accepted.Add(int64(ack.Accepted))
	i.dropped.Add(int64(ack.Dropped))
	return ack, nil
}

// AcceptedCount returns the total number of events acknowledged (for tests and diagnostics).
func (i *instance) AcceptedCount() int64 {
	return i.accepted.Load()
}

// DroppedCount returns observations discarded because the queue was full.
func (i *instance) DroppedCount() int64 {
	return i.dropped.Load()
}

func (i *instance) run() {
	defer i.wg.Done()
	for event := range i.queue {
		_ = i.sink.Write(i.ctx, event)
	}
}

type discardSink struct{}

func (discardSink) Write(context.Context, plugin.Event) error { return nil }

var (
	_ plugin.Factory  = Factory{}
	_ plugin.Observer = (*instance)(nil)
)
