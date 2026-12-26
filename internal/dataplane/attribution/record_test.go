package attribution

import (
	"strings"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
)

func TestBoundedEvidence(t *testing.T) {
	stage := planv1.Stage{Namespace: "a", PluginName: "test", PluginVersion: "v1"}
	trace := &Trace{Buffer: New(1), Pins: []planv1.PinnedPluginVersion{{Namespace: "b", Name: "test", Version: "v1", ImplementationID: "foreign"}}}
	trace.Stage(stage, 1, "selected", "")
	trace.Publish(Record{Result: strings.Repeat("x", 257)})
	trace.Stage(stage, 1, "dispatch", "")
	if trace.Buffer.Dropped() != 2 || (<-trace.Buffer.Records()).ImplementationID != "" {
		t.Fatal("unexpected loss or cross-domain pin")
	}
	trace.Pins[0].Namespace = "a"
	if trace.ImplementationID(stage) != "foreign" {
		t.Fatal("exact pin missing")
	}
	trace.Pins = append(trace.Pins, trace.Pins[0])
	if trace.ImplementationID(stage) != "" {
		t.Fatal("ambiguous pin")
	}
}

func TestDisabledAndSaturatedAllocation(t *testing.T) {
	ctx := t.Context()
	for _, trace := range []*Trace{nil, {Buffer: New(0)}} {
		if n := testing.AllocsPerRun(100, func() {
			trace.Stage(planv1.Stage{}, 0, "selected", "")
			if trace == nil && trace.Context(ctx, 1, "", "", "") != ctx {
				t.Fatal("disabled context changed")
			}
		}); n != 0 {
			t.Fatalf("allocations: %v", n)
		}
	}
}

func TestEngineEvidenceBounds(t *testing.T) {
	long := strings.Repeat("x", 257)
	trace := Trace{Buffer: New(8)}
	invalid := []Record{{FailureKind: long}, {EndpointGeneration: long}, {SignalName: long}, {SignalSource: long}}
	for _, r := range invalid {
		trace.Publish(r)
	}
	trace.Publish(Record{Phase: "engine_lookup", SignalSource: "vllm.prom.v1", SignalAgeKnown: true})
	if trace.Buffer.Dropped() != uint64(len(invalid)) || len(trace.Buffer.Records()) != 1 {
		t.Fatal("unexpected publication count")
	}
	if r := <-trace.Buffer.Records(); r.Observed.IsZero() || !r.SignalAgeKnown || r.SignalAgeMillis != 0 {
		t.Fatal(r)
	}
}
