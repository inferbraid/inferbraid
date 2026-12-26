package perf

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// ResourcePoint holds cumulative counters. Nil means unavailable.
type ResourcePoint struct {
	At                                                    time.Time
	Processes                                             []ProcessPoint
	CgroupCurrentBytes, CgroupPeakBytes, CgroupCPUSeconds *float64
}

// ProcessPoint identifies an externally selected process and its start marker.
type ProcessPoint struct {
	PID                  int
	Start                string
	RSSBytes, CPUSeconds *float64
}

func counter(s string, scale float64) *float64 {
	n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return nil
	}
	v := float64(n) * scale
	return &v
}

func readCounterFile(path string) string {
	b, err := os.ReadFile(path) //nolint:gosec // Local measurement paths selected by the operator.
	if err != nil {
		return ""
	}
	return string(b)
}

func readGroup(dir string, p *ResourcePoint) {
	p.CgroupCurrentBytes = counter(readCounterFile(dir+"/memory.current"), 1)
	p.CgroupPeakBytes = counter(readCounterFile(dir+"/memory.peak"), 1)
	for line := range strings.SplitSeq(readCounterFile(dir+"/cpu.stat"), "\n") {
		if v, ok := strings.CutPrefix(line, "usage_usec "); ok {
			p.CgroupCPUSeconds = counter(v, 1e-6)
		}
	}
}

// Linux exposes the userspace clock frequency in AT_CLKTCK.
func clockTicks() float64 {
	b := []byte(readCounterFile("/proc/self/auxv"))
	width := strconv.IntSize / 8
	word := func(b []byte) uint64 {
		if width == 4 {
			return uint64(binary.NativeEndian.Uint32(b))
		}
		return binary.NativeEndian.Uint64(b)
	}
	for len(b) >= 2*width {
		if word(b) == 17 {
			return float64(word(b[width:]))
		}
		b = b[2*width:]
	}
	return 0
}

func processPoint(pid int, ticks float64) ProcessPoint {
	p := ProcessPoint{PID: pid}
	id := strconv.Itoa(pid)
	switch runtime.GOOS {
	case "linux":
		raw := readCounterFile("/proc/" + id + "/stat")
		fields := strings.Fields(raw[strings.LastIndex(raw, ")")+1:])
		if len(fields) < 22 {
			return p
		}
		p.Start = fields[19]
		p.RSSBytes = counter(fields[21], float64(os.Getpagesize()))
		u, s := counter(fields[11], 1), counter(fields[12], 1)
		if ticks > 0 && u != nil && s != nil {
			cpu := (*u + *s) / ticks
			p.CPUSeconds = &cpu
		}
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/ps", "-p", id, "-o", "lstart=,rss=,time=")
		cmd.Env = []string{"LC_ALL=C"}
		out, err := cmd.Output()
		f := strings.Fields(string(out))
		if err != nil || len(f) != 7 {
			return p
		}
		p.Start = strings.Join(f[:5], " ")
		p.RSSBytes = counter(f[5], 1024)
		minutes, seconds, ok := strings.Cut(f[6], ":")
		if d, err := time.ParseDuration(minutes + "m" + seconds + "s"); ok && err == nil {
			v := d.Seconds()
			p.CPUSeconds = &v
		}
	}
	return p
}

func externalProbe(extra ...int) func() ResourcePoint {
	ids := append([]int(nil), extra...)
	for raw := range strings.SplitSeq(os.Getenv("INFERBRAID_PERF_PIDS"), ",") {
		if id, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && id > 0 && id != os.Getpid() {
			ids = append(ids, id)
		}
	}
	group := os.Getenv("INFERBRAID_PERF_CGROUP")
	if len(ids) == 0 && group == "" {
		return nil
	}
	var ticks float64
	if runtime.GOOS == "linux" {
		ticks = clockTicks()
	}
	return func() ResourcePoint {
		p := ResourcePoint{At: time.Now()}
		for _, id := range ids {
			p.Processes = append(p.Processes, processPoint(id, ticks))
		}
		if group != "" && runtime.GOOS == "linux" {
			readGroup(group, &p)
		}
		return p
	}
}
