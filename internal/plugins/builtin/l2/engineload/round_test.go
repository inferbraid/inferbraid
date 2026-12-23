package engineload_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/engineload"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/vllm"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestQueueWithdrawal(t *testing.T) {
	const single = "vllm:num_requests_waiting 0"
	const a = "vllm:num_requests_waiting{engine=\"a\"} 0"
	const b = "vllm:num_requests_waiting{engine=\"b\"} 99"
	for _, bad := range []string{a + "\n" + b, b + "\n" + a, single + "\nvllm_num_requests_waiting 99", "# absent"} {
		checkWithdrawal(t, "queue", single, bad, "vllm:num_requests_waiting 3", .25)
	}
}

func checkWithdrawal(t *testing.T, metric, single, bad, recovered string, want float64) {
	t.Helper()
	c := &clock{time.Unix(100, 0)}
	store := signals.NewStore(c)
	collector, err := (vllm.Factory{Clock: c}).Create(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	scorer, err := engineload.Factory{}.Create(t.Context(), []byte(`{"metric":"`+metric+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx := engineload.WithStore(t.Context(), store)
	eps := []plugin.Candidate{{ID: "a", Generation: "1", Attrs: map[string]string{}}, {ID: "b", Generation: "1", Attrs: map[string]string{common.AttrMetricsText: single}}}
	var first []plugin.Signal
	for i, body := range []string{single, bad, recovered} {
		eps[0].Attrs[common.AttrMetricsText] = body
		batch, err := collector.(plugin.MetricsCollector).CollectSignals(ctx, plugin.CollectSignalsInput{Endpoints: eps})
		if err != nil {
			t.Fatal(err)
		}
		store.Upsert(batch.Signals, false)
		if i == 0 {
			first = batch.Signals
		} else {
			store.Upsert(first, false)
		}
		result, err := scorer.(plugin.L2Scorer).Score(ctx, plugin.L2DecisionInput{Candidates: eps})
		if err != nil || len(result.Scores) != []int{2, 0, 2}[i] || (i == 2 && result.Scores[0].Score != want) {
			t.Fatalf("body %s scores %+v err %v", body, result, err)
		}
		c.now = c.now.Add(5 * time.Second)
	}
}

func engineFixture(tb testing.TB, n int) (context.Context, plugin.L2Scorer, plugin.L2DecisionInput, *signals.Store, []plugin.Signal) {
	tb.Helper()
	now := time.Now()
	store := signals.NewStore(&clock{now})
	inst, err := engineload.Factory{}.Create(tb.Context(), []byte(`{"metric":"queue"}`))
	if err != nil {
		tb.Fatal(err)
	}
	in := plugin.L2DecisionInput{}
	batch := make([]plugin.Signal, 0, 4*n)
	for i := range n {
		id := strconv.Itoa(i)
		in.Candidates = append(in.Candidates, plugin.Candidate{ID: id, Generation: "1"})
		for _, name := range []string{common.SignalLoadWaitingRequests, common.SignalLoadRunningRequests, common.SignalLoadGPUCacheUsage, common.SignalPrefixApproxHit} {
			batch = append(batch, plugin.Signal{EndpointID: id, Generation: "1", Name: name, Source: common.SourceVLLMProm, SampledAt: now, ExpiresAt: now.Add(time.Minute)})
		}
	}
	store.Upsert(batch, false)
	return engineload.WithStore(tb.Context(), store), inst.(plugin.L2Scorer), in, store, batch
}

func TestAtomicScore(t *testing.T) {
	ctx, scorer, in, store, batch := engineFixture(t, 32)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := scorer.Score(canceled, in); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 200 {
			for j := range batch {
				batch[j].Value = float64(i)
			}
			store.Upsert(batch, false)
		}
	})
	defer wg.Wait()
	for range 200 {
		result, err := scorer.Score(ctx, in)
		if err != nil || len(result.Scores) != 32 {
			t.Fatalf("incomplete score %v", err)
		}
		for _, s := range result.Scores {
			if s.Score != result.Scores[0].Score {
				t.Fatal("mixed rounds")
			}
		}
	}
}

func BenchmarkEngineScore(b *testing.B) {
	for _, n := range []int{32, 128, 384, 512} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			ctx, scorer, in, _, _ := engineFixture(b, n)
			b.ReportAllocs()
			for b.Loop() {
				result, err := scorer.Score(ctx, in)
				if err != nil || len(result.Scores) != n {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestGPUWithdrawal(t *testing.T) {
	const a = `DCGM_FI_DEV_GPU_UTIL{gpu="0"} 99`
	const b = `DCGM_FI_DEV_GPU_UTIL{gpu="1"} 98`
	for _, bad := range []string{a + "\n" + b, b + "\n" + a, "# missing"} {
		checkWithdrawal(t, "gpu_percent", "DCGM_FI_DEV_GPU_UTIL 1", bad, "DCGM_FI_DEV_GPU_UTIL 75", .25)
	}
}
