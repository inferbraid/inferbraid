// Package accesslog writes structured, redacted access logs asynchronously.
package accesslog

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"sync/atomic"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/obsutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers access-log@builtin.
type Factory struct {
	Writer io.Writer
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "access-log",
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
	queue   *obsutil.Queue
	writes  atomic.Int64
	latency atomic.Int64 // nanoseconds of last write, for tests
}

type writerSink struct {
	w       io.Writer
	writes  *atomic.Int64
	latency *atomic.Int64
}

func (s writerSink) Write(_ context.Context, event plugin.Event) error {
	start := time.Now()
	line, err := json.Marshal(map[string]any{
		"id":        event.ID,
		"requestId": event.RequestID,
		"attemptId": event.AttemptID,
		"type":      event.Type,
		"payload":   event.Payload,
	})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	_, err = s.w.Write(line)
	s.writes.Add(1)
	s.latency.Store(time.Since(start).Nanoseconds())
	return err
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{QueueSize: obsutil.DefaultQueueSize}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid access-log config", err)
		}
	}
	if cfg.QueueSize <= 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "queueSize must be positive")
	}
	w := f.Writer
	if w == nil {
		w = io.Discard
		if os.Getenv("INFERBRAID_ACCESS_LOG_STDOUT") == "1" {
			w = os.Stdout
		}
	}
	inst := &instance{}
	inst.queue = obsutil.StartQueue(obsutil.QueueOptions{
		QueueSize: cfg.QueueSize,
		Sink:      writerSink{w: w, writes: &inst.writes, latency: &inst.latency},
	})
	return inst, nil
}

func (i *instance) Close(ctx context.Context) error { return i.queue.Close(ctx) }

// ConsumeEvents enqueues redacted log lines without blocking.
func (i *instance) ConsumeEvents(_ context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	return i.queue.Enqueue(batch), nil
}

func (i *instance) AcceptedCount() int64 { return i.queue.AcceptedCount() }
func (i *instance) DroppedCount() int64  { return i.queue.DroppedCount() }
func (i *instance) Backlog() int64       { return i.queue.Backlog() }
func (i *instance) WriteCount() int64    { return i.writes.Load() }
func (i *instance) LastWriteLatency() time.Duration {
	return time.Duration(i.latency.Load())
}

var (
	_ plugin.Factory  = Factory{}
	_ plugin.Observer = (*instance)(nil)
)
