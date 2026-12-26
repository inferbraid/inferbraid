package vllm_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/vllm"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestCollectSignalsNormalizesLoadHealthAndKV(t *testing.T) {
	t.Parallel()

	const body = `
# HELP vllm:num_requests_running Running requests
vllm:num_requests_running 2
vllm:num_requests_waiting 5
vllm:gpu_cache_usage_perc 0.4
vllm:prefix_cache_hit_rate 0.75
`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	clock := testutil.NewVirtualClock(time.Unix(50_000, 0).UTC())
	inst, err := (vllm.Factory{
		Fetch: common.HTTPFetcher{Client: srv.Client()},
		Clock: clock,
	}).Create(context.Background(), []byte(`{"ttlSeconds":10}`))
	if err != nil {
		t.Fatal(err)
	}
	collector := inst.(plugin.MetricsCollector)

	batch, err := collector.CollectSignals(context.Background(), plugin.CollectSignalsInput{
		PoolID: "pool",
		Endpoints: []plugin.Candidate{{
			ID: "ep-1", Generation: "gen-1",
			Attrs: map[string]string{
				common.AttrMetricsURL:         srv.URL + "/metrics",
				common.AttrHealthModelReady:   "1",
				common.AttrHealthActiveProbe:  "1",
				common.AttrHealthPassiveBreak: "0",
				common.AttrModelVersion:       "llama-3",
				common.AttrCacheDomain:        "ns-a",
				common.AttrKVEventsJSON:       `[{"hit":1,"modelVersion":"llama-3","cacheDomain":"ns-a","sampledUnixMs":49990000,"expiresUnixMs":50010000}]`,
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	byName := map[string]plugin.Signal{}
	for _, sig := range batch.Signals {
		byName[sig.Name] = sig
		if sig.EndpointID != "ep-1" || sig.Generation != "gen-1" {
			t.Fatalf("identity not normalized: %+v", sig)
		}
		if sig.SampledAt.IsZero() || sig.ExpiresAt.IsZero() || sig.Source == "" || sig.SemanticVersion == "" {
			t.Fatalf("missing provenance fields: %+v", sig)
		}
	}

	if byName[common.SignalLoadRunningRequests].Value != 2 {
		t.Fatalf("running=%v", byName[common.SignalLoadRunningRequests].Value)
	}
	if byName[common.SignalPrefixApproxHit].Value != 0.75 {
		t.Fatalf("prefix=%v", byName[common.SignalPrefixApproxHit].Value)
	}
	if byName[common.SignalPrefixApproxHit].SemanticVersion != common.SemanticPrefixV1 {
		t.Fatal("approx prefix must use prefix semantic version")
	}
	if byName[common.SignalKVBlockHit].SemanticVersion != common.SemanticKVV1 {
		t.Fatal("KV events must use isolated kv semantic version")
	}
	if !strings.Contains(byName[common.SignalKVBlockHit].Source, "model=llama-3") {
		t.Fatalf("KV source isolation missing model: %s", byName[common.SignalKVBlockHit].Source)
	}
	if byName[common.SignalHealthModelReady].Source != common.SourceHealthModelReady {
		t.Fatal("health signals must use distinct health sources")
	}
	if byName[common.SignalHealthModelReady].Name == byName[common.SignalLoadRunningRequests].Name {
		t.Fatal("health and load namespaces must differ")
	}
}

func TestPrefixMetricNeverBecomesKV(t *testing.T) {
	t.Parallel()

	inst, err := vllm.Factory{Clock: testutil.NewVirtualClock(time.Unix(1, 0))}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := inst.(plugin.MetricsCollector).CollectSignals(context.Background(), plugin.CollectSignalsInput{
		Endpoints: []plugin.Candidate{{
			ID: "ep", Generation: "g",
			Attrs: map[string]string{
				common.AttrMetricsText: "vllm:prefix_cache_hit_rate 0.9\n",
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, sig := range batch.Signals {
		if sig.Name == common.SignalKVBlockHit {
			t.Fatal("approximate prefix must not be emitted as KV hit")
		}
	}
}

func TestUnavailableScrapeDoesNotFailBatch(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)

	inst, err := (vllm.Factory{
		Fetch: common.HTTPFetcher{Client: srv.Client()},
		Clock: testutil.NewVirtualClock(time.Unix(2, 0)),
	}).Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := inst.(plugin.MetricsCollector).CollectSignals(context.Background(), plugin.CollectSignalsInput{
		Endpoints: []plugin.Candidate{{
			ID: "ep", Generation: "g",
			Attrs: map[string]string{
				common.AttrMetricsURL:       srv.URL,
				common.AttrHealthModelReady: "1",
			},
		}},
	})
	if err != nil {
		t.Fatalf("scrape failure must not fail CollectSignals: %v", err)
	}
	for _, sig := range batch.Signals {
		if sig.Name != common.SignalHealthModelReady && !sig.SampledAt.Equal(sig.ExpiresAt) {
			t.Fatal(sig)
		}
	}
	if len(batch.Signals) < 2 || batch.Signals[len(batch.Signals)-1].Name != common.SignalHealthModelReady {
		t.Fatalf("expected withdrawals and health, got %#v", batch.Signals)
	}
}

type stalledFetcher struct{}

func (stalledFetcher) Fetch(ctx context.Context, url string) ([]byte, error) {
	if url == "slow/metrics" {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return []byte("vllm:num_requests_waiting 3"), nil
}
func TestSlowFirstEndpoint(t *testing.T) {
	inst, err := (vllm.Factory{Fetch: stalledFetcher{}}).Create(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	in := plugin.CollectSignalsInput{Endpoints: []plugin.Candidate{{ID: "slow", Attrs: map[string]string{common.AttrMetricsURL: "slow"}}, {ID: "fast", Attrs: map[string]string{common.AttrMetricsURL: "fast"}}}}
	collector := inst.(plugin.MetricsCollector)
	batch, err := collector.CollectSignals(ctx, in)
	queues := map[string]plugin.Signal{}
	for _, sig := range batch.Signals {
		if sig.Name == common.SignalLoadWaitingRequests {
			queues[sig.EndpointID] = sig
		}
	}
	slow := queues["slow"]
	if err != nil || slow.SampledAt.IsZero() || !slow.SampledAt.Equal(slow.ExpiresAt) || queues["fast"].Value != 3 {
		t.Fatalf("batch %+v err %v", batch, err)
	}
	cancel()
	if _, err := collector.CollectSignals(ctx, in); err == nil {
		t.Fatal("ignored cancellation")
	}
}
