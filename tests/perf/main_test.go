package perf_test

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/inferbraid/inferbraid/tests/perf"
)

var (
	aggregatorOnce sync.Once
	aggregator     *perf.Aggregator
)

func sharedAggregator(t *testing.T) *perf.Aggregator {
	t.Helper()
	requests, concurrency, carrierIters := loadParams()
	aggregatorOnce.Do(func() {
		aggregator = perf.NewAggregator(requests, concurrency, carrierIters)
	})
	return aggregator
}

func TestMain(m *testing.M) {
	code := m.Run()
	if aggregator == nil {
		requests, concurrency, carrierIters := loadParams()
		aggregator = perf.NewAggregator(requests, concurrency, carrierIters)
	}
	dir := os.Getenv("INFERBRAID_PERF_REPORT_DIR")
	if dir == "" {
		dir = "out"
	}
	tmpl := filepath.Join("testdata", "report_template.md")
	if err := aggregator.WriteArtifacts(dir, tmpl); err != nil {
		fmt.Fprintf(os.Stderr, "perf report write failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "wrote perf report: %s/PERF_REPORT.md\n", dir)
	os.Exit(code)
}

func TestReportArtifactsExist(t *testing.T) {
	// Ensure the suite always registers at least the aggregator; artifact
	// existence is asserted after TestMain writes them by re-reading paths
	// that other tests populate. This test only checks template presence.
	if _, err := os.Stat(templatePath()); err != nil {
		t.Fatalf("report template missing: %v", err)
	}
	_ = sharedAggregator(t)
}
