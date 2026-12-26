package perf_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/tests/perf"
)

// TestP1Replay drives one preconfigured arm. Use the same test binary across releases.
func TestP1Replay(t *testing.T) {
	raw := os.Getenv("P1_REPLAY")
	if raw == "" {
		t.Skip("set P1_REPLAY to a frozen replay job")
	}
	var j struct {
		URL, Output                                                  string `json:",omitempty"`
		Model, Mode, Lock, Cell, Arm, Version, Path, Observer, Fault string
		Pair                                                         int
		Rate, Deadline                                               float64
		Seconds                                                      int64
		Input, Tokens, Concurrency                                   int
	}
	if err := json.Unmarshal([]byte(raw), &j); err != nil {
		t.Fatal(err)
	}
	if j.URL == "" || j.Model == "" || (j.Mode != "json" && j.Mode != "sse") || j.Deadline <= 0 || j.Deadline > 3600 {
		t.Fatal("invalid replay job")
	}
	w := candidateWorkload{
		RequestRateRPS: j.Rate, WindowSeconds: j.Seconds, Concurrency: j.Concurrency,
		InputTokenLengths: []int{j.Input, j.Input}, OutputTokenLengths: []int{j.Tokens, j.Tokens},
		LongStreamShare: 1,
	}
	count, err := w.slots()
	if err != nil || count < 1 {
		t.Fatal("invalid replay workload")
	}
	if j.Mode == "json" {
		w.LongStreamShare = 0
	}
	client, _ := newReuseClient()
	client.Timeout = 0
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	defer client.CloseIdleConnections()
	out, err := os.OpenFile(j.Output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // Operator-selected fresh trace.
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	sampler := perf.StartSampler(100*time.Millisecond, os.Getpid())
	m, miss := w.measureSlots(t.Context(), count, time.Duration(j.Deadline*1e9), func(ctx context.Context, s bool, i, o int) candidateSample {
		return candidateChat(ctx, client, j.URL, j.Model, s, i, o)
	})
	sampler.Stop()
	j.URL, j.Output = "", ""
	if err := json.NewEncoder(out).Encode(struct {
		Job      any
		Arrivals []perf.LatencySample
		External []perf.ResourcePoint
	}{j, m.samples, sampler.External()}); err != nil {
		t.Fatal(err)
	}
	if miss != nil {
		t.Error(miss)
	}
}
