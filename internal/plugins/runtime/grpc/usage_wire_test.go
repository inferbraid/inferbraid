package grpccarrier

import (
	"encoding/json"
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

func TestEventUsageKeepsAvailabilityAndPartialCounts(t *testing.T) {
	t.Parallel()
	zero := int64(0)
	input := int64(17)
	for _, tc := range []struct {
		name  string
		usage meta.Usage
		want  *UsageWire
	}{
		{
			name:  "missing",
			usage: meta.Usage{},
			want:  nil,
		},
		{
			name:  "not applicable",
			usage: meta.Usage{Availability: meta.UsageNotApplicable},
			want:  &UsageWire{Availability: string(meta.UsageNotApplicable)},
		},
		{
			name: "partial with explicit zero",
			usage: meta.Usage{
				Availability: meta.UsagePartial, Semantics: "cumulative",
				InputTokens: &input, OutputTokens: &zero,
			},
			want: &UsageWire{
				Availability: string(meta.UsagePartial), Semantics: "cumulative",
				InputTokens: &input, OutputTokens: &zero,
			},
		},
		{
			name: "complete",
			usage: meta.Usage{
				Availability: meta.UsageReported, Semantics: "incremental",
				InputTokens: &input, OutputTokens: &input, TotalTokens: &input,
			},
			want: &UsageWire{
				Availability: string(meta.UsageReported), Semantics: "incremental",
				InputTokens: &input, OutputTokens: &input, TotalTokens: &input,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := usageToWire(tc.usage)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("usage = %#v, want nil", got)
				}
				return
			}
			if got == nil {
				t.Fatal("usage = nil, want a projection")
			}
			if got.Availability != tc.want.Availability || got.Semantics != tc.want.Semantics {
				t.Fatalf("labels = %#v, want %#v", got, tc.want)
			}
			if !sameCount(got.InputTokens, tc.want.InputTokens) ||
				!sameCount(got.OutputTokens, tc.want.OutputTokens) ||
				!sameCount(got.TotalTokens, tc.want.TotalTokens) {
				t.Fatalf("counts = %#v, want %#v", got, tc.want)
			}
			encoded, err := json.Marshal(EventWire{ID: "e", Usage: got})
			if err != nil {
				t.Fatal(err)
			}
			var decoded EventWire
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.Usage == nil || !sameCount(decoded.Usage.InputTokens, tc.want.InputTokens) {
				t.Fatalf("wire round trip lost usage: %s", encoded)
			}
		})
	}
}

func TestEventUsageFromTerminalPayloadFields(t *testing.T) {
	t.Parallel()
	value := int64(3)
	got := eventUsage(map[string]any{
		"usageAvailability": "reported",
		"usageSemantics":    "cumulative",
		"inputTokens":       value,
		"totalTokens":       float64(5),
	})
	if got == nil || got.Availability != "reported" || got.Semantics != "cumulative" {
		t.Fatalf("flattened usage = %#v", got)
	}
	if !sameCount(got.InputTokens, &value) || got.OutputTokens != nil {
		t.Fatalf("flattened counts = %#v", got)
	}
	five := int64(5)
	if !sameCount(got.TotalTokens, &five) {
		t.Fatalf("total = %#v, want 5", got.TotalTokens)
	}
	if eventUsage(map[string]any{"event": "request.completed"}) != nil {
		t.Fatal("event without usage labels must not synthesize usage")
	}
}

func sameCount(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
