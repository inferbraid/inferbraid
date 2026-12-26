package perf

import (
	"errors"
	"math"
	"os"
	"runtime"
	"testing"
	"time"
)

func TestP0Resources(t *testing.T) {
	if peakBytes("linux", 17) != 17408 || peakBytes("darwin", 17) != 17 || peakBytes("other", 17) != -1 {
		t.Fatal("peak units")
	}
	dir := t.TempDir()
	var p ResourcePoint
	readGroup(dir, &p)
	if p.CgroupCurrentBytes != nil || p.CgroupCPUSeconds != nil || p.CgroupPeakBytes != nil {
		t.Fatal(p)
	}
	for file, data := range map[string]string{"memory.current": "0\n", "memory.peak": "4096", "cpu.stat": "usage_usec 250000\n"} {
		if err := os.WriteFile(dir+"/"+file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readGroup(dir, &p)
	if *p.CgroupCPUSeconds != .25 || *p.CgroupCurrentBytes != 0 || *p.CgroupPeakBytes != 4096 {
		t.Fatal(p)
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return
	}
	t.Setenv("INFERBRAID_PERF_PIDS", "")
	sampler := StartSampler(time.Second, os.Getpid(), 2147483647)
	sampler.Stop()
	points := sampler.External()
	if len(points) < 2 {
		t.Fatal(points)
	}
	for _, point := range points {
		live, missing := point.Processes[0], point.Processes[1]
		if live.Start == "" || live.CPUSeconds == nil || live.RSSBytes == nil || missing.RSSBytes != nil || missing.CPUSeconds != nil {
			t.Fatal(point)
		}
	}
}

func TestP0RareFailures(t *testing.T) {
	samples := make([]LatencySample, 200)
	if Summarize(samples, time.Second).Complete(201) {
		t.Fatal("missed arrival passed")
	}
	if _, ok := zeroFailureUpper(samples, 1, 0); ok {
		t.Fatal("invalid alpha")
	}
	upper, ok := zeroFailureUpper(samples, 1, .05)
	if !ok || math.Abs(upper-.0148670392) > 1e-9 || upper <= .001 {
		t.Fatal(upper, ok)
	}
	if _, ok := zeroFailureUpper(samples, 0, .05); ok {
		t.Fatal("unknown independence passed")
	}
	upper, ok = zeroFailureUpper(samples, 20, .05)
	if !ok || math.Abs(upper-.25886555) > 1e-7 {
		t.Fatal(upper, ok)
	}
	for i := range 20 {
		samples[i].Err = errors.New("burst")
		if Summarize(samples, time.Second).Complete(200) {
			t.Fatal("failure passed")
		}
	}
	if badBlocks(samples, 20) != 1 || badBlocks(samples, 1) != 20 {
		t.Fatal("correlated burst split")
	}
	if _, ok := zeroFailureUpper(samples, 20, .05); ok {
		t.Fatal("burst passed")
	}
}
