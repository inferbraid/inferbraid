package perf_test

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/tests/perf"
)

type candidateWorkload struct {
	RequestRateRPS     float64 `json:"requestRateRps"`
	Concurrency        int     `json:"concurrency"`
	WindowSeconds      int64   `json:"windowSeconds"`
	InputTokenLengths  []int   `json:"inputTokenLengths"`
	OutputTokenLengths []int   `json:"outputTokenLengths"`
	LongStreamShare    float64 `json:"longStreamShare"`
}

func loadCandidateWorkload(path, version string) (candidateWorkload, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // Explicit gate config selected by the operator.
	if err != nil {
		return candidateWorkload{}, fmt.Errorf("read production gate config: %w", err)
	}
	var config struct {
		GateVersion      string            `json:"gateVersion"`
		CandidateVersion string            `json:"candidateVersion"`
		Workload         candidateWorkload `json:"workload"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return candidateWorkload{}, fmt.Errorf("decode production gate config: %w", err)
	}
	if config.GateVersion != "production-gate-v1" || config.CandidateVersion != version {
		return candidateWorkload{}, fmt.Errorf("production gate config does not match candidate %q", version)
	}
	return config.Workload, nil
}

func (w candidateWorkload) window() time.Duration {
	return time.Duration(w.WindowSeconds) * time.Second
}

func (w candidateWorkload) slots() (int, error) {
	if w.Concurrency <= 0 || w.WindowSeconds <= 0 || w.WindowSeconds > int64(math.MaxInt64/time.Second) ||
		w.RequestRateRPS <= 0 || math.IsNaN(w.RequestRateRPS) ||
		w.LongStreamShare <= 0 || w.LongStreamShare > 1 || math.IsNaN(w.LongStreamShare) {
		return 0, fmt.Errorf("invalid workload rate, concurrency, window or stream share")
	}
	slots := math.Ceil(w.RequestRateRPS * float64(w.WindowSeconds))
	if slots >= math.Exp2(53) || slots >= float64(math.MaxInt) || math.Floor(slots*w.LongStreamShare) < 1 {
		return 0, fmt.Errorf("workload must schedule a representable number of requests with at least one stream")
	}
	for _, lengths := range [][]int{w.InputTokenLengths, w.OutputTokenLengths} {
		if len(lengths) != 2 || lengths[0] <= 0 || lengths[0] > lengths[1] ||
			(slots == 1 && lengths[0] != lengths[1]) {
			return 0, fmt.Errorf("workload must exercise both configured token lengths")
		}
	}
	return int(slots), nil
}

type candidateSample struct {
	perf.LatencySample
	firstToken time.Duration
}

type candidateMeasurement struct {
	samples    []perf.LatencySample
	tokens     []perf.LatencySample
	streams    int
	streamCuts int
}

// measure starts an evenly paced, bounded-concurrency cohort. Hitting the
// limit is a failed workload, not permission to silently lower its arrival rate.
func (w candidateWorkload) measure(run func(stream bool, input, output int) candidateSample) (candidateMeasurement, error) {
	count, err := w.slots()
	if err != nil {
		return candidateMeasurement{}, err
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var result candidateMeasurement
	slots := make(chan struct{}, min(w.Concurrency, count))
	start := time.Now()
	deadline := start.Add(w.window())
schedule:
	for index := range count {
		offset := time.Duration(float64(index) / w.RequestRateRPS * float64(time.Second))
		if delay := time.Until(start.Add(offset)); delay > 0 {
			time.Sleep(delay)
		}
		if !time.Now().Before(deadline) {
			err = fmt.Errorf("measurement window ended before request %d of %d", index+1, count)
			break
		}
		select {
		case slots <- struct{}{}:
		default:
			err = fmt.Errorf("concurrency limit %d prevented request %d of %d at the configured rate", w.Concurrency, index+1, count)
			break schedule
		}
		stream := math.Floor(float64(index+1)*w.LongStreamShare) > math.Floor(float64(index)*w.LongStreamShare)
		wg.Go(func() {
			defer func() { <-slots }()
			sample := run(stream, w.InputTokenLengths[index%2], w.OutputTokenLengths[index%2])
			mu.Lock()
			defer mu.Unlock()
			result.samples = append(result.samples, sample.LatencySample)
			if stream {
				result.streams++
				if sample.Err != nil {
					result.streamCuts++
				} else {
					result.tokens = append(result.tokens, perf.LatencySample{FirstByte: sample.firstToken})
				}
			}
		})
	}
	if err == nil {
		time.Sleep(time.Until(deadline))
	}
	wg.Wait()
	return result, err
}

func TestCandidateWorkloadUsesConfiguredRateStreamShareAndSizes(t *testing.T) {
	workload := candidateWorkload{
		RequestRateRPS: 5, Concurrency: 2, WindowSeconds: 1, LongStreamShare: 0.4,
		InputTokenLengths: []int{8, 24}, OutputTokenLengths: []int{16, 48},
	}
	var starts, long, short atomic.Int64
	start := time.Now()
	measured, err := workload.measure(func(_ bool, input, output int) candidateSample {
		starts.Add(1)
		switch {
		case input == 8 && output == 16:
			short.Add(1)
		case input == 24 && output == 48:
			long.Add(1)
		default:
			t.Errorf("unexpected size: %d / %d", input, output)
		}
		return candidateSample{}
	})
	if err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 5 || measured.streams != 2 || short.Load() != 3 || long.Load() != 2 {
		t.Fatalf("unexpected schedule: starts=%d streams=%d short=%d long=%d",
			starts.Load(), measured.streams, short.Load(), long.Load())
	}
	if elapsed := time.Since(start); elapsed < workload.window() {
		t.Fatalf("did not pace requests over the measurement window: %s", elapsed)
	}
}

func TestCandidateWorkloadFailsInsteadOfSilentlyReducingRate(t *testing.T) {
	workload := candidateWorkload{
		RequestRateRPS: 20, Concurrency: 1, WindowSeconds: 1, LongStreamShare: 0.5,
		InputTokenLengths: []int{8, 24}, OutputTokenLengths: []int{16, 48},
	}
	var starts atomic.Int64
	_, err := workload.measure(func(bool, int, int) candidateSample {
		starts.Add(1)
		time.Sleep(2 * time.Second)
		return candidateSample{}
	})
	if err == nil || !strings.Contains(err.Error(), "concurrency limit") || starts.Load() != 1 {
		t.Fatalf("workload accepted under-delivery: starts=%d err=%v", starts.Load(), err)
	}
}
