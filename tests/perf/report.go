package perf

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"text/template"
	"time"
)

// BaselineRow is one measured scenario in the report.
type BaselineRow struct {
	External                      []ResourcePoint
	ResourceScope                 string
	TTFT, FrameTPOT, MeanFrameGap string
	MissingTokens                 int
	ID                            string  `json:"id"`
	Evidence                      string  `json:"evidence"`
	N                             int     `json:"n"`
	OK                            int     `json:"ok"`
	Errors                        int     `json:"errors"`
	FirstByteP50                  string  `json:"firstByteP50"`
	LatencyP50                    string  `json:"latencyP50"`
	LatencyP95                    string  `json:"latencyP95"`
	LatencyP99                    string  `json:"latencyP99"`
	ThroughputRPS                 float64 `json:"throughputRps"`
	PeakRSSMiB                    float64 `json:"testProcessLifetimePeakRssMiB"`
	CPUSeconds                    float64 `json:"testProcessCpuSeconds"`
	PeakInFlight                  int64   `json:"peakInFlight"`
	PeakIdleConns                 int64   `json:"peakIdleConns"`
	Notes                         string  `json:"notes"`
}

// MixedPressureRow captures mixed-load peaks and recoverability.
type MixedPressureRow struct {
	External               []ResourcePoint
	PeakInFlight           int64   `json:"peakInFlight"`
	PeakRSSMiB             float64 `json:"testProcessLifetimePeakRssMiB"`
	FailoverRecoveries     int     `json:"failoverRecoveries"`
	HotSwitchHits          int     `json:"hotSwitchHits"`
	LongStreamOK           int     `json:"longStreamOk"`
	SlowClientOK           int     `json:"slowClientOk"`
	DynamicEndpointUpdates int     `json:"dynamicEndpointUpdates"`
	Recovered              bool    `json:"recovered"`
	Notes                  string  `json:"notes"`
}

// RenewalLeadRow records whether RefreshAhead covers the measured budget.
type RenewalLeadRow struct {
	RenewTailP99    string `json:"renewTailP99"`
	SwitchRetry     string `json:"switchRetry"`
	Margin          string `json:"margin"`
	RequiredAhead   string `json:"requiredAhead"`
	ConfiguredAhead string `json:"configuredAhead"`
	Covers          bool   `json:"covers"`
	Notes           string `json:"notes"`
}

// Report is the filled R-02 performance artifact.
type Report struct {
	GeneratedAt  string           `json:"generatedAt"`
	GoVersion    string           `json:"goVersion"`
	GOOS         string           `json:"goos"`
	GOARCH       string           `json:"goarch"`
	NumCPU       int              `json:"numCPU"`
	Requests     int              `json:"requests"`
	Concurrency  int              `json:"concurrency"`
	CarrierIters int              `json:"carrierIters"`
	GitDescribe  string           `json:"gitDescribe"`
	Notes        string           `json:"notes"`
	Baselines    []BaselineRow    `json:"baselines"`
	Mixed        MixedPressureRow `json:"mixedPressure"`
	Renewal      RenewalLeadRow   `json:"renewalLead"`
	Gaps         []string         `json:"gaps"`
}

// Aggregator collects scenario results from parallel tests.
type Aggregator struct {
	mu   sync.Mutex
	data Report
}

// NewAggregator seeds environment metadata.
func NewAggregator(requests, concurrency, carrierIters int) *Aggregator {
	return &Aggregator{data: Report{
		GeneratedAt:  time.Now().UTC().Format(time.RFC3339),
		GoVersion:    runtime.Version(),
		GOOS:         runtime.GOOS,
		GOARCH:       runtime.GOARCH,
		NumCPU:       runtime.NumCPU(),
		Requests:     requests,
		Concurrency:  concurrency,
		CarrierIters: carrierIters,
		GitDescribe:  gitDescribe(),
		Notes:        "Local Mock / loopback measurements only. Not a production SLO.",
		Gaps: []string{
			"Gateway API / EPP deferred (O-03); marked unsupported in the support matrix.",
			"WASM and external RPC rows are carrier Score microbenchmarks, not full Admin→gateway HTTP paths.",
			"No real-model engine numbers; Store PostgreSQL/MySQL and multi-host CP/DP not exercised here.",
			"TLS was disabled on loopback; production TLS/mTLS overhead is unmeasured in this suite.",
		},
	}}
}

// AddBaseline appends one baseline scenario row.
func (a *Aggregator) AddBaseline(row BaselineRow) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.data.Baselines = append(a.data.Baselines, row)
}

// SetMixed records mixed-pressure results.
func (a *Aggregator) SetMixed(row MixedPressureRow) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.data.Mixed = row
}

// SetRenewal records renewal lead-time budget results.
func (a *Aggregator) SetRenewal(row RenewalLeadRow) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.data.Renewal = row
}

// Snapshot returns a copy of the report.
func (a *Aggregator) Snapshot() Report {
	a.mu.Lock()
	defer a.mu.Unlock()
	cp := a.data
	cp.Baselines = append([]BaselineRow(nil), a.data.Baselines...)
	cp.Gaps = append([]string(nil), a.data.Gaps...)
	return cp
}

// WriteArtifacts fills the Markdown template and writes JSON + Markdown.
func (a *Aggregator) WriteArtifacts(reportDir, templatePath string) error {
	report := a.Snapshot()
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	jsonPath := filepath.Join(reportDir, "PERF_REPORT.json")
	if err := os.WriteFile(jsonPath, append(raw, '\n'), 0o600); err != nil {
		return err
	}

	tmplBytes, err := os.ReadFile(templatePath)
	if err != nil {
		return err
	}
	tmpl, err := template.New("perf-report").Parse(string(tmplBytes))
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, report); err != nil {
		return err
	}
	mdPath := filepath.Join(reportDir, "PERF_REPORT.md")
	return os.WriteFile(mdPath, buf.Bytes(), 0o600)
}

// BaselineFromStats builds a report row from measured stats and resources.
func BaselineFromStats(
	id, evidence, notes string,
	stats Stats,
	peakRSS int64,
	cpuSeconds float64,
	marks *Watermarks,
) BaselineRow {
	return BaselineRow{
		ID:            id,
		External:      stats.External,
		MissingTokens: stats.MissingTokens,
		ResourceScope: "mixed test process, lifetime RSS / interval CPU",
		TTFT:          distribution(stats.TTFT),
		FrameTPOT:     distribution(stats.FrameEstimate),
		MeanFrameGap:  distribution(stats.MeanGap),
		Evidence:      evidence,
		N:             stats.N,
		OK:            stats.OK,
		Errors:        stats.Errors,
		FirstByteP50:  durationLabel(stats.FirstByteP50),
		LatencyP50:    stats.LatencyP50.String(),
		LatencyP95:    stats.LatencyP95.String(),
		LatencyP99:    stats.LatencyP99.String(),
		ThroughputRPS: stats.Throughput,
		PeakRSSMiB:    float64(peakRSS) / (1024 * 1024),
		CPUSeconds:    cpuSeconds,
		PeakInFlight:  marks.PeakInFlight(),
		PeakIdleConns: marks.PeakIdle(),
		Notes:         notes,
	}
}

func gitDescribe() string {
	cmd := exec.CommandContext(context.Background(), "git", "describe", "--tags", "--always", "--dirty")
	out, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

func distribution(samples []time.Duration) string {
	if len(samples) == 0 {
		return "N/A"
	}
	return fmt.Sprintf("%v / %v / %v (n=%d)", percentile(samples, 50), percentile(samples, 95), percentile(samples, 99), len(samples))
}
func durationLabel(d time.Duration) string {
	if d == 0 {
		return "N/A"
	}
	return d.String()
}
