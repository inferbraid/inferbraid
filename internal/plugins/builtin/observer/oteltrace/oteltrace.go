// Package oteltrace exports redacted request spans via OTLP/HTTP JSON.
package oteltrace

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

// Factory registers otel-trace@builtin.
type Factory struct {
	Client *http.Client
}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "otel-trace",
		Version:  "builtin",
		Category: plugin.CategoryObserver,
		Runtime:  plugin.RuntimeBuiltin,
		Stages:   []string{plugin.StageConsumeEvents},
		ConfigSchema: `{
			"type":"object",
			"properties":{
				"queueSize":{"type":"integer","minimum":1},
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
	Endpoint  string `json:"endpoint"`
	TimeoutMs int    `json:"timeoutMs"`
}

type instance struct {
	queue    *obsutil.Queue
	exports  atomic.Int64
	failures atomic.Int64
	latency  atomic.Int64
}

type otlpSink struct {
	client   *http.Client
	endpoint string
	exports  *atomic.Int64
	failures *atomic.Int64
	latency  *atomic.Int64
}

func (s otlpSink) Write(ctx context.Context, event plugin.Event) error {
	start := time.Now()
	payload := map[string]any{
		"resourceSpans": []map[string]any{{
			"scopeSpans": []map[string]any{{
				"spans": []map[string]any{{
					"name":              event.Type,
					"traceId":           stableHex(event.RequestID, 32),
					"spanId":            stableHex(event.ID, 16),
					"attributes":        spanAttrs(event),
					"droppedAttributes": 0,
				}},
			}},
		}},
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
	if err != nil {
		s.failures.Add(1)
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.failures.Add(1)
		return fmt.Errorf("otel export status %d", resp.StatusCode)
	}
	s.exports.Add(1)
	return nil
}

func spanAttrs(event plugin.Event) []map[string]any {
	attrs := []map[string]any{
		{"key": "inferbraid.event_id", "value": map[string]any{"stringValue": event.ID}},
		{"key": "inferbraid.request_id", "value": map[string]any{"stringValue": event.RequestID}},
		{"key": "inferbraid.attempt_id", "value": map[string]any{"stringValue": event.AttemptID}},
	}
	if proj, ok := obsutil.ParseUsageProjection(event); ok {
		attrs = append(attrs,
			map[string]any{"key": "inferbraid.result", "value": map[string]any{"stringValue": proj.Result}},
			map[string]any{"key": "inferbraid.external_model", "value": map[string]any{"stringValue": proj.ExternalModel}},
			map[string]any{"key": "inferbraid.upstream_model", "value": map[string]any{"stringValue": proj.UpstreamModel}},
			map[string]any{"key": "inferbraid.client_visible", "value": map[string]any{"boolValue": proj.ClientVisible}},
		)
	}
	return attrs
}

func stableHex(seed string, width int) string {
	if seed == "" {
		seed = "0"
	}
	var b strings.Builder
	for b.Len() < width {
		for _, ch := range seed {
			fmt.Fprintf(&b, "%x", ch)
			if b.Len() >= width {
				break
			}
		}
	}
	return b.String()[:width]
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{QueueSize: obsutil.DefaultQueueSize, TimeoutMs: 1000}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "otel-trace endpoint is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid otel-trace config", err)
	}
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "otel-trace endpoint is required")
	}
	if cfg.QueueSize <= 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "queueSize must be positive")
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
		Sink: otlpSink{
			client:   client,
			endpoint: cfg.Endpoint,
			exports:  &inst.exports,
			failures: &inst.failures,
			latency:  &inst.latency,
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
func (i *instance) ExportCount() int64   { return i.exports.Load() }
func (i *instance) FailureCount() int64  { return i.failures.Load() }
func (i *instance) LastExportLatency() time.Duration {
	return time.Duration(i.latency.Load())
}

var (
	_ plugin.Factory  = Factory{}
	_ plugin.Observer = (*instance)(nil)
)
