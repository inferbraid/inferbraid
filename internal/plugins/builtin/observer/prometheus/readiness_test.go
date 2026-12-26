package prometheus_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/prometheus"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestRegistryExposesOperationalMetricsWithoutIdentityLabels(t *testing.T) {
	t.Parallel()
	registry := prometheus.NewRegistry()
	zero := int64(0)
	registry.Observe(plugin.Event{
		ID: "e1", RequestID: "caller-secret", Type: "request.completed",
		Payload: map[string]any{"event": "request.completed", "status": 200},
	})
	registry.Observe(plugin.Event{
		ID: "e2", RequestID: "caller-secret", Type: "request.failed",
		Payload: map[string]any{"event": "request.failed", "status": 502},
	})
	registry.Observe(plugin.Event{
		ID: "e3", RequestID: "caller-secret", Type: "stream.first_token",
		Payload: map[string]any{"durationMs": 120},
	})
	registry.Observe(plugin.Event{ID: "e4", RequestID: "caller-secret", Type: "stream.aborted"})
	registry.Observe(plugin.Event{ID: "e5", RequestID: "caller-secret", Type: "attempt.failed"})
	registry.Observe(plugin.Event{
		ID: "e6", RequestID: "caller-secret", Type: "observer.dropped",
		Payload: map[string]any{"count": 3},
	})
	registry.Observe(plugin.Event{
		ID: "e7", RequestID: "caller-secret", Type: "usage",
		Payload: map[string]any{
			"requestId": "caller-secret", "attemptId": "a1", "result": "error", "clientVisible": false,
			"usage": meta.Usage{Availability: meta.UsageReported, InputTokens: &zero, TotalTokens: &zero},
		},
	})

	rec := httptest.NewRecorder()
	registry.HandlerWithHostDrops(func() uint64 { return 5 }).ServeHTTP(
		rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil),
	)
	body := rec.Body.String()
	for _, want := range []string{
		"inferbraid_requests_total 2",
		"inferbraid_failed_requests_total 1",
		"inferbraid_first_token_duration_seconds_count 1",
		"inferbraid_sse_abnormal_interrupts_total 1",
		"inferbraid_upstream_attempt_failures_total 1",
		"inferbraid_observer_dropped_total 3",
		"inferbraid_observer_host_dropped_total 5",
		"inferbraid_observer_failed_attempts_total 1",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in metrics:\n%s", want, body)
		}
	}
	for _, forbidden := range []string{"caller-secret", "requestId=", "path="} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("unexpected label %q in metrics:\n%s", forbidden, body)
		}
	}
}

func TestFactoryCanShareRegistryWithHost(t *testing.T) {
	t.Parallel()
	registry := prometheus.NewRegistry()
	inst, err := (prometheus.Factory{Registry: registry}).Create(context.Background(), []byte(`{"queueSize":2}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })
	if got := inst.(interface{ Registry() *prometheus.Registry }).Registry(); got != registry {
		t.Fatal("factory did not use the host registry")
	}
}

func TestObserverDeliveryOutcomes(t *testing.T) {
	registry := prometheus.NewRegistry()
	handler := registry.HandlerWithDeliveryStats(func() prometheus.DeliveryStats {
		return prometheus.DeliveryStats{Accepted: 6, LocalDropped: 1, PluginDropped: 2, InvalidAcks: 3, Timeouts: 4, Errors: 5}
	})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	for _, suffix := range []string{"accepted_total 6", "host_dropped_total 1", "plugin_dropped_total 2", "invalid_ack_total 3", "timeout_total 4", "delivery_error_total 5"} {
		if !strings.Contains(rec.Body.String(), "inferbraid_observer_"+suffix+"\n") {
			t.Fatal(suffix)
		}
	}
}
