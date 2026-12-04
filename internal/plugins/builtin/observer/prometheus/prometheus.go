// Package prometheus implements an in-process Prometheus observer for
// operational scrape endpoints. It never blocks request paths or writes billing queues.
package prometheus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/obsutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers prometheus@builtin.
type Factory struct{}

// Manifest implements plugin.Factory.
func (Factory) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:     "prometheus",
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

// Registry is the scrapeable aggregate state.
type Registry struct {
	mu sync.Mutex

	eventsTotal       int64
	droppedTotal      int64
	clientUsageTokens int64
	attemptUsageTotal int64
	failedAttempts    int64
	byType            map[string]int64
}

func newRegistry() *Registry {
	return &Registry{byType: make(map[string]int64)}
}

func (r *Registry) observe(event plugin.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.eventsTotal++
	r.byType[event.Type]++
	if proj, ok := obsutil.ParseUsageProjection(event); ok {
		r.attemptUsageTotal++
		if strings.EqualFold(proj.Result, "failed") || strings.EqualFold(proj.Result, "error") {
			r.failedAttempts++
		}
		if obsutil.ClientUsageEligible(proj) && proj.Usage != nil && proj.Usage.TotalTokens != nil {
			r.clientUsageTokens += *proj.Usage.TotalTokens
		}
	}
}

// Handler exposes a Prometheus text exposition endpoint.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		var b strings.Builder
		fmt.Fprintf(&b, "# HELP inferbraid_observer_events_total Observer events accepted.\n")
		fmt.Fprintf(&b, "# TYPE inferbraid_observer_events_total counter\n")
		fmt.Fprintf(&b, "inferbraid_observer_events_total %d\n", r.eventsTotal)
		fmt.Fprintf(&b, "# HELP inferbraid_observer_client_usage_tokens_total Client-visible usage tokens only.\n")
		fmt.Fprintf(&b, "# TYPE inferbraid_observer_client_usage_tokens_total counter\n")
		fmt.Fprintf(&b, "inferbraid_observer_client_usage_tokens_total %d\n", r.clientUsageTokens)
		fmt.Fprintf(&b, "# HELP inferbraid_observer_attempt_usage_total Per-attempt usage events.\n")
		fmt.Fprintf(&b, "# TYPE inferbraid_observer_attempt_usage_total counter\n")
		fmt.Fprintf(&b, "inferbraid_observer_attempt_usage_total %d\n", r.attemptUsageTotal)
		fmt.Fprintf(&b, "# HELP inferbraid_observer_failed_attempts_total Failed attempts (excluded from client usage).\n")
		fmt.Fprintf(&b, "# TYPE inferbraid_observer_failed_attempts_total counter\n")
		fmt.Fprintf(&b, "inferbraid_observer_failed_attempts_total %d\n", r.failedAttempts)
		for typ, n := range r.byType {
			safe := strings.ReplaceAll(typ, `"`, "")
			fmt.Fprintf(&b, "inferbraid_observer_events_by_type{type=%q} %d\n", safe, n)
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(b.String()))
	})
}

type instance struct {
	queue    *obsutil.Queue
	registry *Registry
	dropped  atomic.Int64
}

type registrySink struct {
	registry *Registry
}

func (s registrySink) Write(_ context.Context, event plugin.Event) error {
	s.registry.observe(event)
	return nil
}

// Create implements plugin.Factory.
func (Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
	cfg := config{QueueSize: obsutil.DefaultQueueSize}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return nil, plugin.WrapError(plugin.KindInvalidOutput, "bad_config", "invalid prometheus observer config", err)
		}
	}
	if cfg.QueueSize <= 0 {
		return nil, plugin.NewError(plugin.KindInvalidOutput, "bad_config", "queueSize must be positive")
	}
	reg := newRegistry()
	q := obsutil.StartQueue(obsutil.QueueOptions{QueueSize: cfg.QueueSize, Sink: registrySink{registry: reg}})
	return &instance{queue: q, registry: reg}, nil
}

func (i *instance) Close(ctx context.Context) error { return i.queue.Close(ctx) }

// ConsumeEvents enqueues without blocking on scrape consumers.
func (i *instance) ConsumeEvents(_ context.Context, batch plugin.EventBatch) (plugin.EventAck, error) {
	ack := i.queue.Enqueue(batch)
	i.dropped.Add(int64(ack.Dropped))
	i.registry.mu.Lock()
	i.registry.droppedTotal += int64(ack.Dropped)
	i.registry.mu.Unlock()
	return ack, nil
}

// Registry exposes scrape state for process wiring and tests.
func (i *instance) Registry() *Registry { return i.registry }

// AcceptedCount proxies queue stats.
func (i *instance) AcceptedCount() int64 { return i.queue.AcceptedCount() }

// DroppedCount proxies queue stats.
func (i *instance) DroppedCount() int64 { return i.queue.DroppedCount() }

// Backlog proxies queue depth.
func (i *instance) Backlog() int64 { return i.queue.Backlog() }

var (
	_ plugin.Factory  = Factory{}
	_ plugin.Observer = (*instance)(nil)
)
