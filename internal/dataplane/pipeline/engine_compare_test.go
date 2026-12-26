package pipeline_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/dataplane/attribution"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/dataplane/signals"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/engineload"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/l2/pick"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/vllm"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type queueFixture string

func (f queueFixture) Fetch(_ context.Context, url string) ([]byte, error) {
	if url == "a/metrics" {
		if f == "timeout" {
			return nil, context.DeadlineExceeded
		}
		if f == "missing" {
			return []byte("# no queue"), nil
		}
		return []byte("vllm:num_requests_waiting{engine=\"0\"} " + string(f)), nil
	}
	return []byte("vllm:num_requests_waiting 0"), nil
}

func TestOfflineEngineComparison(t *testing.T) {
	for _, tc := range []struct {
		sample, reason string
		age            int
	}{
		{"0", "fresh", 1},
		{"99", "fresh", 1},
		{"missing", "withdrawn", 1},
		{"timeout", "withdrawn", 1},
		{"expired", "expired", 15},
		{"generation", "missing", 1},
		{"1.5", "invalid_value", 1},
	} {
		t.Run(tc.sample, func(t *testing.T) {
			clock := testutil.NewVirtualClock(time.Unix(100, 0))
			store := signals.NewStore(clock)
			ctx := t.Context()
			plan := decisionPlan()
			eps := []planv1.StaticEndpoint{{ID: "a", Address: "https://a.example.test", Generation: "1", Selectable: true}, {ID: "b", Address: "https://b.example.test", Generation: "1", Selectable: true}}
			plan.Pools[0].StaticEndpoints = eps
			collect := func(f queueFixture) {
				inst, err := (vllm.Factory{Clock: clock, Fetch: f}).Create(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				endpoints := make([]plugin.Candidate, 0, len(eps))
				for _, ep := range eps {
					endpoints = append(endpoints, plugin.Candidate{ID: ep.ID, Generation: ep.Generation, Attrs: map[string]string{common.AttrMetricsURL: ep.ID}})
				}
				batch, err := inst.(plugin.MetricsCollector).CollectSignals(ctx, plugin.CollectSignalsInput{Endpoints: endpoints})
				if err != nil {
					t.Fatal(err)
				}
				store.Upsert(batch.Signals, false)
			}
			collect("99")
			clock.Advance(5 * time.Second)
			switch tc.sample {
			case "generation":
				collect("99")
				eps[0].Generation = "2"
			case "expired":
				collect("99")
			default:
				collect(queueFixture(tc.sample))
			}
			clock.Advance(time.Duration(tc.age) * time.Second)
			engine, err := (engineload.Factory{}).Create(ctx, []byte(`{"metric":"queue"}`))
			if err != nil {
				t.Fatal(err)
			}
			// Model only the static external score contract. No RPC or dynamic attributes.
			static := fakeL2Scorer{scores: []plugin.CandidateScore{{CandidateID: "a", Score: 1}, {CandidateID: "b", Score: 1}}}
			run := func(scorer plugin.L2Scorer) string {
				ctx := t.Context()
				if scorer == engine {
					ctx = engineload.WithStore(ctx, store)
				}
				runner := pipeline.New()
				picker, err := (pick.Factory{}).Create(ctx, []byte(`{"mode":"topk-weighted","scores":{"a":1,"b":1}}`))
				if err != nil {
					t.Fatal(err)
				}
				runner.L2Pickers = map[string]plugin.L2Picker{"pick": picker.(plugin.L2Picker)}
				plan.Stages = []planv1.Stage{{MountID: "pick", Scope: "pool/pool-a", Category: "l2", Stage: plugin.StagePick}}
				if scorer != nil {
					runner.L2Scorers = map[string]plugin.L2Scorer{"score": scorer}
					plan.Stages = append(plan.Stages, planv1.Stage{MountID: "score", Scope: "pool/pool-a", Category: "l2", Stage: plugin.StageScore, Optional: scorer == engine, ScoreWeight: 1})
				}
				var choices []byte
				for n := range 64 {
					id := fmt.Sprintf("request-%d-synthetic", n)
					trace := &attribution.Trace{Buffer: attribution.New(16), Base: attribution.Record{RequestID: id}}
					decision, err := runner.Decide(ctx, pipeline.DecisionRequest{Trace: trace, RequestID: id, Plan: plan, Entry: plan.EntryMatches[0], Route: plan.AuthorizedRoutes[0]})
					if err != nil {
						t.Fatal(err)
					}
					if err := decision.Finish(ctx, plugin.FinishReasonCompleted); err != nil {
						t.Fatal(err)
					}
					choices = append(choices, decision.Endpoint.ID...)
					var lookup, skipped bool
					for len(trace.Buffer.Records()) > 0 {
						r := <-trace.Buffer.Records()
						switch r.Phase {
						case "engine_lookup":
							lookup = true
							if r.Result != tc.reason || r.MountID != "score" || r.EndpointGeneration != eps[0].Generation || r.AttemptID != id+"/attempt/1" {
								t.Fatal(r)
							}
							if tc.reason == "missing" && (r.SignalAgeKnown || r.SignalSource != "") {
								t.Fatal(r)
							}
							if tc.reason != "missing" && (!r.SignalAgeKnown || r.SignalAgeMillis != int64(tc.age*1000) || r.SignalSource != common.SourceVLLMProm) {
								t.Fatal(r)
							}
						case "score_skipped":
							skipped = r.Result == "empty"
						}
					}
					if lookup != (scorer == engine) || skipped != (scorer == engine && tc.reason != "fresh") || trace.Buffer.Dropped() != 0 {
						t.Fatal("unexpected host evidence")
					}
				}
				return string(choices)
			}
			baseline := run(nil)
			if run(static) != baseline {
				t.Fatal("static scores changed equal weights")
			}
			actual := run(engine.(plugin.L2Scorer))
			if tc.sample == "99" {
				if strings.Count(actual, "b") <= strings.Count(baseline, "b") {
					t.Fatal("no shift away from backlog")
				}
			} else if actual != baseline {
				t.Fatal("expected identical weighted choices")
			}
		})
	}
}
