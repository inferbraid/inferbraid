// Package perf implements repeatable R-02 performance baselines and reports.
package perf

import (
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// LatencySample records one completed request.
type LatencySample struct {
	PlannedOffset, DispatchDelay        time.Duration
	FirstContent, LastContent, Terminal time.Duration
	ContentFrames                       int
	OutputTokens                        *int64
	Missed, TimedOut, Truncated         bool
	FirstByte                           time.Duration
	Total                               time.Duration
	Err                                 error `json:"-"`
	Failed, Stream, ReadError           bool
}

func (s LatencySample) failed() bool {
	return s.Err != nil || s.Failed || s.Missed || s.TimedOut || s.Truncated || s.ReadError
}

// FrameTPOT estimates inter-token time only when both denominators are observable.
func (s LatencySample) FrameTPOT() (time.Duration, bool) {
	if s.failed() || s.ContentFrames < 2 || s.OutputTokens == nil || *s.OutputTokens < 2 {
		return 0, false
	}
	return (s.LastContent - s.FirstContent) / time.Duration(*s.OutputTokens-1), true
}

// Stats summarizes a batch of latency samples.
type Stats struct {
	External                     []ResourcePoint
	TTFT, FrameEstimate, MeanGap []time.Duration
	MissingTokens                int
	N                            int
	OK                           int
	Errors                       int
	FirstByteP50                 time.Duration
	FirstByteP95                 time.Duration
	FirstByteP99                 time.Duration
	LatencyP50                   time.Duration
	LatencyP95                   time.Duration
	LatencyP99                   time.Duration
	Throughput                   float64
	Elapsed                      time.Duration
}

// Summarize computes percentiles from successful samples.
func Summarize(samples []LatencySample, elapsed time.Duration) Stats {
	out := Stats{N: len(samples), Elapsed: elapsed}
	first := make([]time.Duration, 0, len(samples))
	total := make([]time.Duration, 0, len(samples))
	for _, sample := range samples {
		if sample.failed() {
			out.Errors++
			continue
		}
		out.OK++
		if sample.FirstByte > 0 {
			first = append(first, sample.FirstByte)
		}
		if sample.ContentFrames > 0 {
			out.TTFT = append(out.TTFT, sample.FirstContent)
		}
		if sample.ContentFrames > 1 {
			if sample.OutputTokens == nil {
				out.MissingTokens++
			}
			out.MeanGap = append(out.MeanGap, (sample.LastContent-sample.FirstContent)/time.Duration(sample.ContentFrames-1))
		}
		if d, ok := sample.FrameTPOT(); ok {
			out.FrameEstimate = append(out.FrameEstimate, d)
		}
		total = append(total, sample.Total)
	}
	out.FirstByteP50 = percentile(first, 50)
	out.FirstByteP95 = percentile(first, 95)
	out.FirstByteP99 = percentile(first, 99)
	out.LatencyP50 = percentile(total, 50)
	out.LatencyP95 = percentile(total, 95)
	out.LatencyP99 = percentile(total, 99)
	if elapsed > 0 {
		out.Throughput = float64(out.OK) / elapsed.Seconds()
	}
	return out
}

func percentile(values []time.Duration, p int) time.Duration {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), values...)
	slices.Sort(sorted)
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[len(sorted)-1]
	}
	idx := (p*len(sorted) - 1) / 100
	return sorted[idx]
}

// ResourceSnapshot is a point-in-time process resource sample.
type ResourceSnapshot struct {
	RSSBytes   int64
	CPUSeconds float64
	At         time.Time
}

func peakBytes(platform string, raw int64) int64 {
	switch platform {
	case "darwin":
		return raw
	case "linux":
		return raw * 1024
	}
	return -1
}

// SampleSelfResources reads RUSAGE_SELF (Linux Maxrss is KiB).
func SampleSelfResources() ResourceSnapshot {
	var usage unix.Rusage
	if unix.Getrusage(unix.RUSAGE_SELF, &usage) != nil {
		return ResourceSnapshot{RSSBytes: -1, CPUSeconds: -1, At: time.Now()}
	}
	rss := peakBytes(runtime.GOOS, usage.Maxrss)
	cpu := float64(usage.Utime.Sec) + float64(usage.Utime.Usec)/1e6 +
		float64(usage.Stime.Sec) + float64(usage.Stime.Usec)/1e6
	return ResourceSnapshot{RSSBytes: rss, CPUSeconds: cpu, At: time.Now()}
}

// Watermarks tracks peak concurrency and idle connection estimates.
type Watermarks struct {
	inFlight     atomic.Int64
	peakInFlight atomic.Int64
	peakIdle     atomic.Int64
}

// Enter increments the in-flight counter and updates the peak.
func (w *Watermarks) Enter() {
	cur := w.inFlight.Add(1)
	for {
		peak := w.peakInFlight.Load()
		if cur <= peak || w.peakInFlight.CompareAndSwap(peak, cur) {
			return
		}
	}
}

// Leave decrements the in-flight counter.
func (w *Watermarks) Leave() { w.inFlight.Add(-1) }

// ObserveIdle records an idle-connection watermark observation.
func (w *Watermarks) ObserveIdle(n int64) {
	for {
		peak := w.peakIdle.Load()
		if n <= peak || w.peakIdle.CompareAndSwap(peak, n) {
			return
		}
	}
}

// PeakInFlight returns the highest observed in-flight count.
func (w *Watermarks) PeakInFlight() int64 { return w.peakInFlight.Load() }

// PeakIdle returns the highest observed idle-connection estimate.
func (w *Watermarks) PeakIdle() int64 { return w.peakIdle.Load() }

// Sampler periodically samples RSS while work runs.
type Sampler struct {
	probe  func() ResourcePoint
	points []ResourcePoint
	stop   chan struct{}
	wg     sync.WaitGroup

	mu      sync.Mutex
	peakRSS int64
	start   ResourceSnapshot
	end     ResourceSnapshot
}

// StartSampler begins background RSS sampling.
func StartSampler(interval time.Duration, pids ...int) *Sampler {
	if interval <= 0 {
		interval = 20 * time.Millisecond
	}
	s := &Sampler{stop: make(chan struct{}), start: SampleSelfResources()}
	s.probe = externalProbe(pids...)
	s.capture()
	s.peakRSS = s.start.RSSBytes
	s.wg.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
				s.capture()
				snap := SampleSelfResources()
				s.mu.Lock()
				if snap.RSSBytes > s.peakRSS {
					s.peakRSS = snap.RSSBytes
				}
				s.mu.Unlock()
			}
		}
	})
	return s
}

// Stop ends sampling and returns peak RSS plus CPU delta.
func (s *Sampler) Stop() (peakRSS int64, cpuSeconds float64) {
	close(s.stop)
	s.wg.Wait()
	s.capture()
	s.end = SampleSelfResources()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.end.RSSBytes > s.peakRSS {
		s.peakRSS = s.end.RSSBytes
	}
	if s.start.CPUSeconds < 0 || s.end.CPUSeconds < s.start.CPUSeconds {
		return s.peakRSS, -1
	}
	return s.peakRSS, s.end.CPUSeconds - s.start.CPUSeconds
}

func (s *Sampler) capture() {
	if s.probe != nil {
		s.points = append(s.points, s.probe())
	}
}

// External returns the external time series after Stop.
func (s *Sampler) External() []ResourcePoint { return s.points }

// Complete requires every planned attempt to succeed.
func (s Stats) Complete(planned int) bool {
	return planned > 0 && s.N == planned && s.OK == planned && s.Errors == 0
}

// independentSize is zero unless the design establishes independent,
// identically distributed reset blocks. One denotes independent requests.
func zeroFailureUpper(samples []LatencySample, independentSize int, alpha float64) (float64, bool) {
	if independentSize <= 0 || len(samples) == 0 || len(samples)%independentSize != 0 || !(alpha > 0 && alpha < 1) || badBlocks(samples, independentSize) != 0 {
		return 0, false
	}
	return -math.Expm1(math.Log(alpha) / float64(len(samples)/independentSize)), true
}

func badBlocks(samples []LatencySample, size int) int {
	bad := 0
	for block := range slices.Chunk(samples, size) {
		if slices.ContainsFunc(block, LatencySample.failed) {
			bad++
		}
	}
	return bad
}
