package engineload_test

import (
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/engineload"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func TestEngineScoreIsolation(t *testing.T) {
	for _, test := range []struct {
		metric, name string
		sample, want float64
	}{
		{"gpu_percent", common.SignalGPUUtilization, 25, .75},
		{"queue", common.SignalLoadWaitingRequests, 3, .25},
		{"kv_usage", common.SignalLoadGPUCacheUsage, .25, .75},
		{"prefix_ratio", common.SignalPrefixApproxHit, .25, .25},
	} {
		t.Run(test.metric, func(t *testing.T) {
			c := &clock{time.Now()}
			store := signals.NewStore(c)
			inst, err := engineload.Factory{}.Create(t.Context(), []byte(`{"metric":"`+test.metric+`"}`))
			if err != nil {
				t.Fatal(err)
			}
			in := plugin.L2DecisionInput{Candidates: []plugin.Candidate{{ID: "a", Generation: "1"}, {ID: "b", Generation: "1"}}}
			score := func(view *signals.Store, want int) {
				t.Helper()
				result, err := inst.(plugin.L2Scorer).Score(engineload.WithStore(t.Context(), view), in)
				if err != nil || len(result.Scores) != want || (want > 0 && result.Scores[0].Score != test.want) {
					t.Fatalf("scores %+v err %v", result, err)
				}
			}
			sample := plugin.Signal{EndpointID: "a", Generation: "1", Name: test.name, Value: test.sample, SampledAt: c.now, ExpiresAt: c.now.Add(time.Second), Source: common.SourceVLLMProm}
			store.Upsert([]plugin.Signal{sample}, false)
			score(store, 0)
			sample.EndpointID = "b"
			store.Upsert([]plugin.Signal{sample}, false)
			score(store, 2)
			score(store.NewScope(), 0)
			in.Candidates[1].Generation = "2"
			score(store, 0)
			in.Candidates[1].Generation = "1"
			c.now = c.now.Add(time.Second)
			score(store, 0)
		})
	}
}
