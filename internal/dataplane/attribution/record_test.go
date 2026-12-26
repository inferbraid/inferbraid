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
