package common_test

import (
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/metrics/common"
)

func TestParsePromTextLabels(t *testing.T) {
	t.Parallel()
	samples, err := common.ParsePromText([]byte(`
# TYPE demo gauge
demo{job="a",instance="i\"x"} 1.5
plain 2
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 2 {
		t.Fatalf("len=%d", len(samples))
	}
	if samples[0].Labels["job"] != "a" || samples[0].Labels["instance"] != `i"x` {
		t.Fatalf("labels=%v", samples[0].Labels)
	}
	if samples[1].Value != 2 {
		t.Fatalf("value=%v", samples[1].Value)
	}
}

func TestAmbiguousGPUSamplesAreSkipped(t *testing.T) {
	samples := []common.Sample{{Name: "gpu", Value: 90}, {Name: "gpu", Value: 10}}
	mapping := []common.MetricMapping{{PromName: "gpu", SignalName: common.SignalGPUUtilization}}
	if got := common.BuildMappedSignals(samples, common.NormalizeOptions{}, mapping); len(got) != 0 {
		t.Fatal(got)
	}
	if got := common.BuildMappedSignals(samples[:1], common.NormalizeOptions{}, mapping); len(got) != 1 || got[0].Value != 90 {
		t.Fatal(got)
	}
}
