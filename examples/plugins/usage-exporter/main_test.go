package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
)

func TestConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		raw   string
		valid bool
	}{
		{name: "default", raw: "", valid: true},
		{name: "stdout", raw: `{"sink":"stdout"}`, valid: true},
		{name: "absolute file", raw: `{"sink":"/tmp/usage.jsonl","maxBatch":8}`, valid: true},
		{name: "relative file", raw: `{"sink":"usage.jsonl"}`},
		{name: "unknown field", raw: `{"sink":"stdout","bogus":1}`},
		{name: "trailing value", raw: `{"sink":"stdout"} {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseConfig([]byte(tc.raw))
			if tc.valid && err != nil {
				t.Fatalf("parseConfig(%q): %v", tc.raw, err)
			}
			if !tc.valid && err == nil {
				t.Fatalf("parseConfig(%q) should fail", tc.raw)
			}
		})
	}
}

func TestConsumeEventsRedactsAndCounts(t *testing.T) {
	var out bytes.Buffer
	e := &exporter{cfg: config{Sink: "stdout", MaxBatch: 128}, out: &out}
	zero := int64(0)
	in := &pluginv1.EventBatch{Events: []*pluginv1.Event{
		{
			Id: "e1", RequestId: "r1", AttemptId: "a1", Type: "request.completed",
			PayloadJson: []byte(`{"event":"request.completed","poolId":"p","body":"secret","authorization":"bearer","attrs":{"k":"v"}}`),
			Usage:       &pluginv1.Usage{Availability: "reported", InputTokens: &zero, TotalTokens: &zero},
		},
		{Id: "", RequestId: "r2", Type: "request.completed"}, // missing id -> dropped
	}}
	ack, err := e.ConsumeEvents(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if ack.GetAccepted() != 1 || ack.GetDropped() != 1 {
		t.Fatalf("ack = %v, want 1 accepted / 1 dropped", ack)
	}
	line := out.String()
	if strings.Contains(line, "secret") || strings.Contains(line, "bearer") || strings.Contains(line, "attrs") {
		t.Fatalf("sink leaked a forbidden field: %s", line)
	}
	var rec record
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Schema != "usage-exporter/v1" || rec.RequestID != "r1" || rec.Usage == nil ||
		rec.Usage.GetAvailability() != "reported" || rec.Usage.InputTokens == nil || *rec.Usage.InputTokens != 0 {
		t.Fatalf("record = %#v", rec)
	}
}

func TestUsageAvailabilityDistinctions(t *testing.T) {
	var out bytes.Buffer
	e := &exporter{cfg: config{Sink: "stdout", MaxBatch: 128}, out: &out}
	in := &pluginv1.EventBatch{Events: []*pluginv1.Event{
		{Id: "e1", RequestId: "r", Type: "usage"}, // absent
		{Id: "e2", RequestId: "r", Type: "usage", Usage: &pluginv1.Usage{Availability: "not_applicable"}},
		{Id: "e3", RequestId: "r", Type: "usage", Usage: &pluginv1.Usage{Availability: "partial", InputTokens: func() *int64 { v := int64(5); return &v }()}},
	}}
	ack, err := e.ConsumeEvents(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if ack.GetAccepted() != 3 {
		t.Fatalf("ack = %v, want all accepted", ack)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d", len(lines))
	}
	var first record
	_ = json.Unmarshal([]byte(lines[0]), &first)
	if first.Usage != nil {
		t.Fatalf("absent usage became a record: %#v", first.Usage)
	}
	var second, third record
	_ = json.Unmarshal([]byte(lines[1]), &second)
	_ = json.Unmarshal([]byte(lines[2]), &third)
	if second.Usage.GetAvailability() != "not_applicable" || second.Usage.InputTokens != nil {
		t.Fatalf("not-applicable lost its meaning: %#v", second.Usage)
	}
	if third.Usage.GetAvailability() != "partial" || third.Usage.OutputTokens != nil {
		t.Fatalf("partial usage lost its meaning: %#v", third.Usage)
	}
}

func TestDescribe(t *testing.T) {
	got, err := (&exporter{}).Describe(context.Background(), &pluginv1.DescribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetName() != "usage-exporter" || got.GetCategory() != "observer" ||
		len(got.GetStages()) != 1 || got.GetStages()[0] != "ConsumeEvents" ||
		got.GetContractVersion() != contract || got.GetImplementationId() != implID {
		t.Fatalf("describe = %v", got)
	}
}
