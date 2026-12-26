package perf_test

import (
	"context"
	"encoding/json"
	"errors"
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

type candidateSample struct{ perf.LatencySample }

type candidateMeasurement struct {
	samples    []perf.LatencySample
	tokens     []perf.LatencySample
	streams    int
	streamCuts int
}

// measure starts an evenly paced, bounded-concurrency cohort. Hitting the
// limit is a failed workload, not permission to silently lower its arrival rate.
func (w candidateWorkload) measure(ctx context.Context, timeout time.Duration, run func(context.Context, bool, int, int) candidateSample) (candidateMeasurement, error) {
	count, err := w.slots()
	if err != nil {
		return candidateMeasurement{}, err
	}
	return w.measureSlots(ctx, count, timeout, run)
}

// measureSlots also supports a homogeneous JSON replay after separate validation.
func (w candidateWorkload) measureSlots(ctx context.Context, count int, timeout time.Duration, run func(context.Context, bool, int, int) candidateSample) (candidateMeasurement, error) {
	var err error
	if timeout <= 0 {
		return candidateMeasurement{}, errors.New("missing arrival timeout")
	}
	samples := make([]perf.LatencySample, count)
	slots := make(chan struct{}, min(w.Concurrency, count))
	var wg sync.WaitGroup
	start := time.Now()
	end := start.Add(w.window())
	streaming := func(i int) bool {
		return math.Floor(float64(i+1)*w.LongStreamShare) > math.Floor(float64(i)*w.LongStreamShare)
	}
	for i := range count {
		offset := time.Duration(float64(i) / w.RequestRateRPS * float64(time.Second))
		planned := start.Add(offset)
		if delay := time.Until(planned); delay > 0 {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
			}
		}
		samples[i] = perf.LatencySample{PlannedOffset: offset, Missed: true, Err: errors.New("arrival missed window")}
		if ctx.Err() != nil || !time.Now().Before(end) {
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			samples[i].Err = fmt.Errorf("concurrency limit %d prevented request %d", w.Concurrency, i+1)
			continue
		}
		wg.Go(func() {
			defer func() { <-slots }()
			cutoff := planned.Add(timeout)
			requestCtx, cancel := context.WithDeadline(ctx, cutoff)
			defer cancel()
			sent := time.Now()
			if !sent.Before(end) || requestCtx.Err() != nil || !sent.Before(cutoff) {
				return
			}
			sample := run(requestCtx, streaming(i), w.InputTokenLengths[i%2], w.OutputTokenLengths[i%2]).LatencySample
			sample.PlannedOffset = offset
			sample.DispatchDelay = sent.Sub(planned)
			sample.Total = time.Since(planned)
			for _, d := range []*time.Duration{&sample.FirstByte, &sample.FirstContent, &sample.LastContent, &sample.Terminal} {
				if *d > 0 {
					*d += sample.DispatchDelay
				}
			}
			if sample.Total >= timeout || errors.Is(sample.Err, context.DeadlineExceeded) || errors.Is(requestCtx.Err(), context.DeadlineExceeded) {
				sample.TimedOut = true
				sample.Err = errors.Join(context.DeadlineExceeded, sample.Err)
			}
			samples[i] = sample
		})
	}
	select {
	case <-time.After(time.Until(end)):
	case <-ctx.Done():
	}
	wg.Wait()
	result := candidateMeasurement{samples: samples}
	for i, sample := range samples {
		samples[i].Failed = sample.Err != nil
		samples[i].Stream = streaming(i)
		if sample.Missed && err == nil {
			err = sample.Err
		}
		if streaming(i) {
			result.streams++
			if sample.Truncated {
				result.streamCuts++
			}
			if sample.Err == nil {
				result.tokens = append(result.tokens, perf.LatencySample{FirstByte: sample.FirstContent})
			}
		}
	}
	return result, err
}

func TestCandidateWorkloadUsesConfiguredRateStreamShareAndSizes(t *testing.T) {
	workload := candidateWorkload{
		RequestRateRPS: 5, Concurrency: 2, WindowSeconds: 1, LongStreamShare: 0.4,
		InputTokenLengths: []int{8, 24}, OutputTokenLengths: []int{16, 48},
	}
	var starts, long, short atomic.Int64
	start := time.Now()
	measured, err := workload.measure(t.Context(), 3*time.Second, func(_ context.Context, _ bool, input, output int) candidateSample {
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
	measured, err := workload.measure(t.Context(), 3*time.Second, func(context.Context, bool, int, int) candidateSample {
		starts.Add(1)
		time.Sleep(2 * time.Second)
		return candidateSample{}
	})
	if len(measured.samples) != 20 || !measured.samples[19].Missed || err == nil || !strings.Contains(err.Error(), "concurrency limit") || starts.Load() != 1 {
		t.Fatalf("workload accepted under-delivery: starts=%d err=%v", starts.Load(), err)
	}
}
