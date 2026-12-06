package rerank_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/rerank"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestRerankKeepsIndexesAndNoInventedUsage(t *testing.T) {
	t.Parallel()
	inst, err := rerank.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	metaOut, err := inst.(plugin.Decoder).Decode(context.Background(), []byte(
		`{"model":"r1","query":"q","documents":["a","b","c"]}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	usage := metaOut.Extensions["usage"].(meta.Usage)
	if usage.Availability != meta.UsageNotApplicable {
		t.Fatalf("usage = %+v", usage)
	}
	_, err = inst.(plugin.Encoder).Encode(context.Background(), 200, []byte(
		`{"results":[{"index":2,"relevance_score":0.9}]}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inst.(plugin.Encoder).Encode(context.Background(), 200, []byte(
		`{"results":[{"index":9,"relevance_score":0.9}]}`,
	)); err == nil {
		t.Fatal("expected out-of-range index rejection")
	}
}
