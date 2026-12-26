// Package prometheus implements an in-process Prometheus observer for
// operational scrape endpoints. It never blocks request paths or writes billing queues.
package prometheus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/obsutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// Factory registers prometheus@builtin. When Registry is set, the host can
// expose the same aggregate through its protected metrics endpoint.
type Factory struct {
	Registry *Registry
}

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

var histogramBuckets = []float64{0.05, 0.1, 0.2, 0.5, 1, 2, 5, 10}

var metricEventTypes = []string{
	"request.completed", "request.failed", "usage", "attempt.failed",
	"stream.aborted", "stream.first_token", "observer.dropped",
}

// Registry is the scrapeable aggregate state. Labels are fixed and bounded;
// request IDs, identities, and raw content never enter metrics.
type Registry struct {
	mu sync.Mutex

	eventsTotal       int64
	droppedTotal      int64
	clientUsageTokens int64
	attemptUsageTotal int64
	failedAttempts    int64
	requestsTotal     int64
	failedRequests    int64
	sseAbnormal       int64
	attemptFailures   int64
	firstTokenCount   int64
	firstTokenSum     float64
	firstTokenBuckets []int64
	byType            map[string]int64
}

// NewRegistry returns a registry for process wiring and tests.
func NewRegistry() *Registry {
	return &Registry{
		byType:            make(map[string]int64),
		firstTokenBuckets: make([]int64, len(histogramBuckets)),
	}
}

func (r *Registry) observe(event plugin.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.eventsTotal++
	if canonical := canonicalType(event.Type); canonical != "" {
		r.byType[canonical]++
	}
	if event.Type == "request.completed" || event.Type == "request.failed" {
		r.requestsTotal++
		if event.Type == "request.failed" {
			r.failedRequests++
		}
	}
	if event.Type == "stream.aborted" {
		r.sseAbnormal++
	}
	if event.Type == "attempt.failed" {
		r.attemptFailures++
	}
	if event.Type == "stream.first_token" {
		seconds := durationSeconds(event.Payload)
		r.firstTokenCount++
		r.firstTokenSum += seconds
		for i, bound := range histogramBuckets {
			if seconds <= bound {
				r.firstTokenBuckets[i]++
			}
		}
	}
	if event.Type == "observer.dropped" {
		if count, ok := payloadInt(event.Payload, "count"); ok {
			r.droppedTotal += count
		}
	}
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

// Observe feeds one already-redacted event into the aggregate.
func (r *Registry) Observe(event plugin.Event) { r.observe(event) }

// Handler exposes a Prometheus text exposition endpoint.
func (r *Registry) Handler() http.Handler {
	return r.HandlerWithHostDrops(nil)
}

// HandlerWithHostDrops also exports drops before events reach a plugin queue.
func (r *Registry) HandlerWithHostDrops(hostDrops func() uint64) http.Handler {
	if hostDrops == nil {
		return r.HandlerWithDeliveryStats(nil)
	}
	return r.HandlerWithDeliveryStats(func() DeliveryStats { return DeliveryStats{LocalDropped: hostDrops()} })
}

// DeliveryStats uses process-wide counters without high-cardinality labels.
type DeliveryStats struct {
	Accepted, LocalDropped, PluginDropped, InvalidAcks, Timeouts, Errors uint64
}

// HandlerWithDeliveryStats exposes the host and plugin outcomes separately.
func (r *Registry) HandlerWithDeliveryStats(snapshot func() DeliveryStats) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var stats DeliveryStats
		if snapshot != nil {
			stats = snapshot()
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		var b strings.Builder
		counter(&b, "inferbraid_observer_events_total", "Observer events accepted.", r.eventsTotal)
		counter(&b, "inferbraid_observer_dropped_total", "Observation events dropped by bounded queues.", r.droppedTotal)
		if snapshot != nil {
			b.WriteString("# HELP inferbraid_observer_host_dropped_total Observer deliveries dropped by the data plane before invoking a mount.\n")
			b.WriteString("# TYPE inferbraid_observer_host_dropped_total counter\n")
			fmt.Fprintf(&b, "inferbraid_observer_host_dropped_total %d\n", stats.LocalDropped)
			for _, metric := range []struct {
				name, help string
				value      uint64
			}{
				{"accepted", "Event deliveries accepted with a valid acknowledgement.", stats.Accepted},
				{"plugin_dropped", "Event deliveries dropped by a plugin with a valid acknowledgement.", stats.PluginDropped},
				{"invalid_ack", "Observer batches with invalid acknowledgement counts.", stats.InvalidAcks},
				{"timeout", "Observer batches with an expired deadline.", stats.Timeouts},
				{"delivery_error", "Other failed observer batches.", stats.Errors},
			} {
				name := "inferbraid_observer_" + metric.name + "_total"
				fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n%s %d\n", name, metric.help, name, name, metric.value)
			}
		}
		counter(&b, "inferbraid_requests_total", "Requests reaching the data plane.", r.requestsTotal)
		counter(&b, "inferbraid_failed_requests_total", "Requests that did not complete successfully.", r.failedRequests)
		counter(&b, "inferbraid_sse_abnormal_interrupts_total", "Committed SSE streams interrupted abnormally.", r.sseAbnormal)
		counter(&b, "inferbraid_upstream_attempt_failures_total", "Upstream attempts that failed before commitment.", r.attemptFailures)
		counter(&b, "inferbraid_observer_client_usage_tokens_total", "Client-visible usage tokens only.", r.clientUsageTokens)
		counter(&b, "inferbraid_observer_attempt_usage_total", "Per-attempt usage events.", r.attemptUsageTotal)
		counter(&b, "inferbraid_observer_failed_attempts_total", "Failed attempts (excluded from client usage).", r.failedAttempts)
		for _, typ := range metricEventTypes {
			if n := r.byType[typ]; n > 0 {
				fmt.Fprintf(&b, "inferbraid_observer_events_by_type{type=%q} %d\n", typ, n)
			}
		}
		b.WriteString("# HELP inferbraid_first_token_duration_seconds First useful SSE content latency.\n")
		b.WriteString("# TYPE inferbraid_first_token_duration_seconds histogram\n")
		for i, bound := range histogramBuckets {
			fmt.Fprintf(&b, "inferbraid_first_token_duration_seconds_bucket{le=%q} %d\n",
				strconv.FormatFloat(bound, 'f', -1, 64), r.firstTokenBuckets[i])
		}
		fmt.Fprintf(&b, "inferbraid_first_token_duration_seconds_bucket{le=\"+Inf\"} %d\n", r.firstTokenCount)
		fmt.Fprintf(&b, "inferbraid_first_token_duration_seconds_sum %g\n", r.firstTokenSum)
		fmt.Fprintf(&b, "inferbraid_first_token_duration_seconds_count %d\n", r.firstTokenCount)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(b.String()))
	})
}

func counter(b *strings.Builder, name, help string, value int64) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s counter\n%s %d\n", name, help, name, name, value)
}

func canonicalType(value string) string {
	if slices.Contains(metricEventTypes, value) {
		return value
	}
	return ""
}

func durationSeconds(payload map[string]any) float64 {
	if value, ok := payload["durationMs"]; ok {
		switch typed := value.(type) {
		case int64:
			return float64(typed) / 1000
		case float64:
			return typed / 1000
		case int:
			return float64(typed) / 1000
		}
	}
	return 0
}

func payloadInt(payload map[string]any, key string) (int64, bool) {
	if value, ok := payload[key]; ok {
		switch typed := value.(type) {
		case int64:
			return typed, true
		case int:
			return int64(typed), true
		case float64:
			return int64(typed), true
		}
	}
	return 0, false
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
func (f Factory) Create(_ context.Context, raw []byte) (plugin.Instance, error) {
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
	reg := f.Registry
	if reg == nil {
		reg = NewRegistry()
	}
	q := obsutil.StartQueue(obsutil.QueueOptions{
		QueueSize:     cfg.QueueSize,
		MaxEventBytes: 1 << 20,
		Sink:          registrySink{registry: reg},
	})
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
