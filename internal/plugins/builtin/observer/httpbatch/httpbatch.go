// Package httpbatch ships redacted observation batches to an approved HTTPS sink.
package httpbatch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/obsutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers http-batch-sink@builtin.
type Factory struct {
	Client *http.Client
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "http-batch-sink",
		Version:  "builtin",
		Category: plugin.CategoryObserver,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageConsumeEvents},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"queueSize":{"type":"integer","minimum":1},
				"batchMax":{"type":"integer","minimum":1},
				"endpoint":{"type":"string","minLength":1},
				"timeoutMs":{"type":"integer","minimum":1}
			},
			"required":["endpoint"],
			"additionalProperties":false
		}`,
	}
}

type config struct {
	QueueSize int    `json:"queueSize"`
	BatchMax  int    `json:"batchMax"`
	Endpoint  string `json:"endpoint"`
	TimeoutMs int    `json:"timeoutMs"`
}

type instance struct {
	queue    *obsutil.Queue
	calls    atomic.Int64
	failures atomic.Int64
	latency  atomic.Int64
}

type batchSink struct {
	client   *http.Client
	endpoint string
	calls    *atomic.Int64
	failures *atomic.Int64
	latency  *atomic.Int64
}

type wireBatch struct {
	Events []wireEvent `json:"events"`
}

type wireEvent struct {
	ID        string         `json:"id"`
	RequestID string         `json:"requestId"`
	AttemptID string         `json:"attemptId"`
	Type      string         `json:"type"`
	Payload   map[string]any `json:"payload,omitempty"`
}

func (s batchSink) WriteBatch(ctx context.Context, events []plugin.Event) error {
	start := time.Now()
	payload := wireBatch{Events: make([]wireEvent, 0, len(events))}
	for _, event := range events {
		payload.Events = append(payload.Events, wireEvent{
			ID: event.ID, RequestID: event.RequestID, AttemptID: event.AttemptID,
			Type: event.Type, Payload: event.Payload,
		})
	}
	body, err := json.Marshal(payload)
	if err != nil {
		s.failures.Add(1)
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(body))
	if err != nil {
		s.failures.Add(1)
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	s.latency.Store(time.Since(start).Nanoseconds())
	s.calls.Add(1)
	if err != nil {
		s.failures.Add(1)
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.failures.Add(1)
		return fmt.Errorf("http-batch-sink status %d", resp.StatusCode)
	}
	return nil
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{QueueSize: obsutil.DefaultQueueSize, BatchMax: 32, TimeoutMs: 1000}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "http-batch-sink endpoint is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid http-batch-sink config", err)
	}
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "http-batch-sink endpoint is required")
	}
	if !strings.HasPrefix(cfg.Endpoint, "https://") && !strings.HasPrefix(cfg.Endpoint, "http://") {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "http-batch-sink endpoint must be http(s)")
	}
	if cfg.QueueSize <= 0 || cfg.BatchMax <= 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "queueSize and batchMax must be positive")
	}
	client := f.Client
	if client == nil {
		client = &http.Client{Timeout: time.Duration(cfg.TimeoutMs) * time.Millisecond}
	} else if client.Timeout == 0 && cfg.TimeoutMs > 0 {
		clone := *client
		clone.Timeout = time.Duration(cfg.TimeoutMs) * time.Millisecond
		client = &clone
	}
	inst := &instance{}
	inst.queue = obsutil.StartQueue(obsutil.QueueOptions{
		QueueSize: cfg.QueueSize,
		BatchMax:  cfg.BatchMax,
		BatchSink: batchSink{
			client: client, endpoint: cfg.Endpoint,
			calls: &inst.calls, failures: &inst.failures, latency: &inst.latency,
		},
	})
	return inst, nil
}

func (i *instance) Close(ctx context.Context) error { return i.queue.Close(ctx) }

func (i *instance) ConsumeEvents(_ context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	return i.queue.Enqueue(batch), nil
}

func (i *instance) AcceptedCount() int64 { return i.queue.AcceptedCount() }
func (i *instance) DroppedCount() int64  { return i.queue.DroppedCount() }
func (i *instance) Backlog() int64       { return i.queue.Backlog() }
func (i *instance) CallCount() int64     { return i.calls.Load() }
func (i *instance) FailureCount() int64  { return i.failures.Load() }
func (i *instance) LastCallLatency() time.Duration {
	return time.Duration(i.latency.Load())
}

var (
	_ plugin.Factory  = Factory{}
	_ plugin.Observer = (*instance)(nil)
)
