package prometheus_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/observer/prometheus"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func token(n int64) *int64 { return new(n) }

func TestPrometheusUsageKeepsFailedAttemptsOutOfClientTotals(t *testing.T) {
	t.Parallel()

	inst, err := prometheus.Factory{}.Create(context.Background(), []byte(`{"queueSize":64}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })
	obs := inst.(plugin.Observer)
	reg := inst.(interface{ Registry() *prometheus.Registry }).Registry()

	ack, err := obs.ConsumeEvents(context.Background(), plugin.EventBatch{Events: []plugin.Event{
		{
			ID: "e1", RequestID: "r1", AttemptID: "a1", Type: "usage",
			Payload: map[string]any{
				"eventId": "e1", "requestId": "r1", "attemptId": "a1",
				"namespace": "ns", "entryId": "entry", "externalModel": "ext",
				"upstreamModel": "up", "poolId": "pool", "result": "success",
				"clientVisible": true, "integrity": "reported",
				"usage": meta.Usage{Availability: meta.UsageReported, TotalTokens: token(10)},
			},
		},
		{
			ID: "e2", RequestID: "r1", AttemptID: "a2", Type: "usage",
			Payload: map[string]any{
				"eventId": "e2", "requestId": "r1", "attemptId": "a2",
				"result": "failed", "clientVisible": false, "integrity": "reported",
				"usage": meta.Usage{Availability: meta.UsageReported, TotalTokens: token(99)},
			},
		},
		{
			ID: "e3", RequestID: "r2", AttemptID: "a3", Type: "access",
			Payload: map[string]any{"authorization": "Bearer secret", "path": "/v1/chat"},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if ack.Accepted != 3 {
		t.Fatalf("ack=%+v", ack)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if inst.(interface{ Backlog() int64 }).Backlog() == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	srv := httptest.NewServer(reg.Handler())
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	text := string(body)
	if !strings.Contains(text, "inferbraid_observer_client_usage_tokens_total 10") {
		t.Fatalf("client usage mixed failed attempt tokens:\n%s", text)
	}
	if !strings.Contains(text, "inferbraid_observer_failed_attempts_total 1") {
		t.Fatalf("missing failed attempt counter:\n%s", text)
	}
	if strings.Contains(text, "Bearer") || strings.Contains(text, "secret") {
		t.Fatal("secrets must not appear in metrics exposition")
	}
}
