// Package accesslog writes structured, redacted access logs asynchronously.
package accesslog

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"slices"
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
			"properties":{
				"queueSize":{"type":"integer","minimum":1},
				"workers":{"type":"integer","minimum":1,"maximum":8},
				"maxEventBytes":{"type":"integer","minimum":256},
				"maxStringLen":{"type":"integer","minimum":16},
				"events":{"type":"array","items":{"type":"string"}},
				"fields":{"type":"array","items":{"type":"string"}}
			},
			"additionalProperties":false
		}`,
	}
}

type config struct {
	QueueSize     int      `json:"queueSize"`
	Workers       int      `json:"workers"`
	MaxEventBytes int      `json:"maxEventBytes"`
	MaxStringLen  int      `json:"maxStringLen"`
	Events        []string `json:"events"`
	Fields        []string `json:"fields"`
}

var allowedEvents = []string{
	"request.completed", "request.failed", "usage", "attempt.failed",
	"stream.aborted", "stream.first_token",
}

// Production defaults are normalized host fields. Raw host, path, caller
// request ID, headers, and bodies are never in the allow-list.
var allowedFields = []string{
	"event", "requestId", "attemptId", "namespace", "entryId", "routeKey",
	"operationId", "listener", "status", "durationMs", "result", "failureKind",
	"poolId", "attempts", "hostRequestId", "stream", "clientVisible", "usage",
}

type instance struct {
	queue           *obsutil.Queue
	writes          atomic.Int64
	latency         atomic.Int64 // nanoseconds of last write, for tests
	filteredDropped atomic.Int64
	events          []string
	fields          []string
}

type writerSink struct {
	w       io.Writer
	fields  []string
	writes  *atomic.Int64
	latency *atomic.Int64
}

func (s writerSink) Write(_ context.Context, event plugin.Event) error {
	start := time.Now()
	line, err := json.Marshal(project(event, s.fields))
	if err != nil {
		return err
	}
	line = append(line, '\n')
	_, err = s.w.Write(line)
	s.writes.Add(1)
	s.latency.Store(time.Since(start).Nanoseconds())
	return err
}

func project(event plugin.Event, fields []string) map[string]any {
	redacted := obsutil.RedactEvent(event)
	available := map[string]any{
		"event":         event.Type,
		"requestId":     redacted.RequestID,
		"attemptId":     redacted.AttemptID,
		"hostRequestId": nil,
	}
	payload := redacted.Payload
	maps.Copy(available, payload)
	result := make(map[string]any, len(fields))
	for _, field := range fields {
		value, ok := available[field]
		if !ok || value == nil || value == "" {
			continue
		}
		result[field] = value
	}
	return result
}

// Create implements plugin.Factory.
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{
		QueueSize: obsutil.DefaultQueueSize, Workers: 1,
		MaxEventBytes: 4096, MaxStringLen: 256,
		Events: allowedEvents, Fields: allowedFields,
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid access-log config", err)
		}
	}
	if cfg.QueueSize <= 0 || cfg.Workers <= 0 || cfg.Workers > 8 ||
		cfg.MaxEventBytes < 256 || cfg.MaxStringLen < 16 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "access-log bounds are invalid")
	}
	cfg.Events = intersect(cfg.Events, allowedEvents)
	cfg.Fields = intersect(cfg.Fields, allowedFields)
	if len(cfg.Events) == 0 || len(cfg.Fields) == 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "access-log whitelist is empty")
	}
	w := f.Writer
	if w == nil {
		w = io.Discard
		if os.Getenv("INFERBRAID_ACCESS_LOG_STDOUT") == "1" {
			w = os.Stdout
		}
	}
	inst := &instance{events: cfg.Events, fields: cfg.Fields}
	inst.queue = obsutil.StartQueue(obsutil.QueueOptions{
		QueueSize:     cfg.QueueSize,
		Workers:       cfg.Workers,
		MaxEventBytes: cfg.MaxEventBytes,
		MaxStringLen:  cfg.MaxStringLen,
		Sink: writerSink{
			w: w, fields: cfg.Fields, writes: &inst.writes, latency: &inst.latency,
		},
	})
	return inst, nil
}

func (i *instance) Close(ctx context.Context) error { return i.queue.Close(ctx) }

// ConsumeEvents enqueues redacted log lines without blocking.
func (i *instance) ConsumeEvents(_ context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	filtered := plugin.EventBatch{}
	dropped := 0
	for _, event := range batch.Events {
		if !slices.Contains(i.events, event.Type) {
			dropped++
			continue
		}
		filtered.Events = append(filtered.Events, event)
	}
	ack := i.queue.Enqueue(filtered)
	i.filteredDropped.Add(int64(dropped))
	ack.Dropped += dropped
	return ack, nil
}

func (i *instance) AcceptedCount() int64 { return i.queue.AcceptedCount() }
func (i *instance) DroppedCount() int64 {
	return i.queue.DroppedCount() + i.filteredDropped.Load()
}
func (i *instance) Backlog() int64    { return i.queue.Backlog() }
func (i *instance) WriteCount() int64 { return i.writes.Load() }
func (i *instance) LastWriteLatency() time.Duration {
	return time.Duration(i.latency.Load())
}

func intersect(values, allowed []string) []string {
	var result []string
	for _, value := range values {
		if slices.Contains(allowed, value) && !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	return result
}

var (
	_ plugin.Factory  = Factory{}
	_ plugin.Observer = (*instance)(nil)
)
