package sglang_test

import (
	"context"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/sglang"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestSGLangCollectSignals(t *testing.T) {
	t.Parallel()

	inst, err := (sglang.Factory{Clock: testutil.NewVirtualClock(time.Unix(70, 0))}).Create(
		context.Background(), []byte(`{"ttlSeconds":5}`),
	)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := inst.(plugin.MetricsCollector).CollectSignals(context.Background(), plugin.CollectSignalsInput{
		Endpoints: []plugin.Candidate{{
			ID: "ep", Generation: "g",
			Attrs: map[string]string{
				common.AttrMetricsText: "sglang:num_running_requests 3\nsglang:num_queue_requests 1\nsglang:prefix_cache_hit_rate 0.5\n",
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]float64{}
	for _, sig := range batch.Signals {
		found[sig.Name] = sig.Value
		if sig.Source != common.SourceSGLangProm {
			t.Fatalf("source=%s", sig.Source)
		}
	}
	if found[common.SignalLoadRunningRequests] != 3 || found[common.SignalPrefixApproxHit] != 0.5 {
		t.Fatalf("found=%v", found)
	}
}
