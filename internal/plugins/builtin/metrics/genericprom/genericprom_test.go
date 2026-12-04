package genericprom_test

import (
	"context"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/genericprom"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestGenericPromMappingsAndRejectKVPromotion(t *testing.T) {
	t.Parallel()

	inst, err := (genericprom.Factory{Clock: testutil.NewVirtualClock(time.Unix(9, 0))}).Create(
		context.Background(),
		[]byte(`{"mappings":{"custom_running":"inferbraid.load.running_requests","custom_prefix":"inferbraid.prefix.approx_hit_ratio","custom_kv":"inferbraid.kv.block_hit"}}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := inst.(plugin.MetricsCollector).CollectSignals(context.Background(), plugin.CollectSignalsInput{
		Endpoints: []plugin.Candidate{{
			ID: "e", Generation: "g",
			Attrs: map[string]string{
				common.AttrMetricsText: "custom_running 4\ncustom_prefix 0.2\ncustom_kv 1\n",
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var sawKV bool
	var sawLoad bool
	for _, sig := range batch.Signals {
		if sig.Name == common.SignalKVBlockHit {
			sawKV = true
		}
		if sig.Name == common.SignalLoadRunningRequests && sig.Value == 4 {
			sawLoad = true
		}
		if sig.Source != common.SourceGenericProm && sig.Name != common.SignalHealthModelReady {
			// health not present; load/prefix should be generic-prom
			if sig.Name == common.SignalLoadRunningRequests || sig.Name == common.SignalPrefixApproxHit {
				if sig.Source != common.SourceGenericProm {
					t.Fatalf("source=%s", sig.Source)
				}
			}
		}
	}
	if !sawLoad {
		t.Fatal("expected mapped load signal")
	}
	if sawKV {
		t.Fatal("generic-prom must not promote mappings to KV hits")
	}
}

func TestGenericPromRequiresMappings(t *testing.T) {
	t.Parallel()
	_, err := genericprom.Factory{}.Create(context.Background(), []byte(`{}`))
	if err == nil {
		t.Fatal("expected config error")
	}
}
