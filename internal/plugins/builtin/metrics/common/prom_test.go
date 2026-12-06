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
