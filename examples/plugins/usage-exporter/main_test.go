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
		{name: "zero maxBatch", raw: `{"sink":"stdout","maxBatch":0}`},
		{name: "excessive maxBatch", raw: `{"sink":"stdout","maxBatch":129}`},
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

func TestMountConfigMustMatchProcess(t *testing.T) {
	e := &exporter{cfg: config{Sink: "/tmp/usage.jsonl", MaxBatch: 8}}
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{name: "exact match", raw: `{"sink":"/tmp/usage.jsonl","maxBatch":8}`, want: true},
		{name: "empty config", raw: ``},
		{name: "empty object", raw: `{}`},
		{name: "sink mismatch", raw: `{"sink":"/tmp/other.jsonl","maxBatch":8}`},
		{name: "maxBatch mismatch", raw: `{"sink":"/tmp/usage.jsonl","maxBatch":128}`},
		{name: "default maxBatch mismatch", raw: `{"sink":"/tmp/usage.jsonl"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.ValidateConfig(context.Background(), &pluginv1.ValidateConfigRequest{Config: []byte(tc.raw)})
			if err != nil || got.GetOk() != tc.want {
				t.Fatalf("ValidateConfig(%q) = %v, %v; want ok=%t", tc.raw, got, err, tc.want)
			}
		})
	}
}

func TestConsumeEventsRespectsConfiguredMaxBatch(t *testing.T) {
	var out bytes.Buffer
	e := &exporter{cfg: config{Sink: "stdout", MaxBatch: 2}, out: &out}
	events := []*pluginv1.Event{
		{Id: "e1", RequestId: "r1", Type: "usage"},
		{Id: "e2", RequestId: "r2", Type: "usage"},
		{Id: "e3", RequestId: "r3", Type: "usage"},
	}
	if _, err := e.ConsumeEvents(context.Background(), &pluginv1.EventBatch{Events: events}); err == nil {
		t.Fatal("batch of 3 must be rejected when maxBatch=2")
	}
	ack, err := e.ConsumeEvents(context.Background(), &pluginv1.EventBatch{Events: events[:2]})
	if err != nil || ack.GetAccepted() != 2 {
		t.Fatalf("batch of 2 = %v, %v", ack, err)
	}
}
