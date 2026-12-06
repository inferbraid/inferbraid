// Package perf implements repeatable R-02 performance baselines and reports.
package perf

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// LatencySample records one completed request.
type LatencySample struct {
	FirstByte time.Duration
	Total     time.Duration
	Err       error
}

// Stats summarizes a batch of latency samples.
type Stats struct {
	N            int
	OK           int
	Errors       int
	FirstByteP50 time.Duration
	FirstByteP95 time.Duration
	FirstByteP99 time.Duration
	LatencyP50   time.Duration
	LatencyP95   time.Duration
	LatencyP99   time.Duration
	Throughput   float64
	Elapsed      time.Duration
}

// Summarize computes percentiles from successful samples.
func Summarize(samples []LatencySample, elapsed time.Duration) Stats {
	out := Stats{N: len(samples), Elapsed: elapsed}
	first := make([]time.Duration, 0, len(samples))
	total := make([]time.Duration, 0, len(samples))
	for _, sample := range samples {
		if sample.Err != nil {
			out.Errors++
			continue
		}
		out.OK++
		first = append(first, sample.FirstByte)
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
	idx := (p * (len(sorted) - 1)) / 100
	return sorted[idx]
}

// ResourceSnapshot is a point-in-time process resource sample.
type ResourceSnapshot struct {
	RSSBytes   int64
	CPUSeconds float64
	At         time.Time
}

// SampleSelfResources reads RUSAGE_SELF (Linux Maxrss is KiB).
func SampleSelfResources() ResourceSnapshot {
	var usage unix.Rusage
	_ = unix.Getrusage(unix.RUSAGE_SELF, &usage)
	rss := usage.Maxrss * 1024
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
	stop chan struct{}
	wg   sync.WaitGroup

	mu      sync.Mutex
	peakRSS int64
	start   ResourceSnapshot
	end     ResourceSnapshot
}

// StartSampler begins background RSS sampling.
func StartSampler(interval time.Duration) *Sampler {
	if interval <= 0 {
		interval = 20 * time.Millisecond
	}
	s := &Sampler{stop: make(chan struct{}), start: SampleSelfResources()}
	s.peakRSS = s.start.RSSBytes
	s.wg.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-ticker.C:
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
	s.end = SampleSelfResources()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.end.RSSBytes > s.peakRSS {
		s.peakRSS = s.end.RSSBytes
	}
	return s.peakRSS, s.end.CPUSeconds - s.start.CPUSeconds
}
