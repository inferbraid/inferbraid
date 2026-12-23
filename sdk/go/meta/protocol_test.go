package meta_test

import (
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

func TestParseOpenAIResponsesUsagePreservesFourStates(t *testing.T) {
	t.Parallel()
	reported, seen := meta.ParseOpenAIResponsesUsage([]byte(`{"usage":{"input_tokens":0,"output_tokens":3,"total_tokens":3}}`), false)
	if !seen || reported.Availability != meta.UsageReported || reported.InputTokens == nil ||
		*reported.InputTokens != 0 || reported.TotalTokens == nil || *reported.TotalTokens != 3 ||
		reported.Semantics != "cumulative" {
		t.Fatalf("reported = %#v, seen = %v", reported, seen)
	}
	partial, seen := meta.ParseOpenAIResponsesUsage([]byte(`{"usage":{"input_tokens":4}}`), false)
	if !seen || partial.Availability != meta.UsagePartial || partial.OutputTokens != nil || partial.TotalTokens != nil {
		t.Fatalf("partial = %#v", partial)
	}
	missing, seen := meta.ParseOpenAIResponsesUsage([]byte(`{"output":[]}`), false)
	if seen || missing.Availability != meta.UsageMissing || missing.InputTokens != nil {
		t.Fatalf("missing = %#v, seen = %v", missing, seen)
	}
	streamed, seen := meta.ParseOpenAIResponsesUsage([]byte(
		"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":2,\"output_tokens\":5,\"total_tokens\":7}}}\n\n"), true)
	if !seen || streamed.Availability != meta.UsageReported || *streamed.TotalTokens != 7 {
		t.Fatalf("streamed = %#v, seen = %v", streamed, seen)
	}
}

func TestParseAnthropicMessagesUsagePreservesZeroAndNull(t *testing.T) {
	t.Parallel()
	reported, seen := meta.ParseAnthropicMessagesUsage([]byte(`{"usage":{"input_tokens":0,"output_tokens":0}}`), false)
	if !seen || reported.Availability != meta.UsageReported || reported.InputTokens == nil ||
		*reported.InputTokens != 0 || reported.OutputTokens == nil || *reported.OutputTokens != 0 ||
		reported.TotalTokens != nil {
		t.Fatalf("reported = %#v, seen = %v", reported, seen)
	}
	partial, seen := meta.ParseAnthropicMessagesUsage([]byte(`{"usage":{"input_tokens":4}}`), false)
	if !seen || partial.Availability != meta.UsagePartial || partial.OutputTokens != nil {
		t.Fatalf("partial = %#v", partial)
	}
	missing, seen := meta.ParseAnthropicMessagesUsage([]byte(`{"content":[]}`), false)
	if seen || missing.Availability != meta.UsageMissing {
		t.Fatalf("missing = %#v, seen = %v", missing, seen)
	}
	streamed, seen := meta.ParseAnthropicMessagesUsage([]byte(
		"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":8,\"output_tokens\":1}}}\n\n"+
			"data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":6}}\n\n"), true)
	if !seen || streamed.Availability != meta.UsageReported || *streamed.InputTokens != 8 ||
		*streamed.OutputTokens != 6 || streamed.TotalTokens != nil {
		t.Fatalf("streamed = %#v, seen = %v", streamed, seen)
	}
}

func TestNegativeUsageNeverReachesObservers(t *testing.T) {
	for _, parse := range []func([]byte, bool) (meta.Usage, bool){meta.ParseOpenAIChatUsage, meta.ParseAnthropicMessagesUsage, meta.ParseOpenAIResponsesUsage} {
		u, ok := parse([]byte(`{"usage":{"prompt_tokens":0,"input_tokens":0,"output_tokens":-1,"completion_tokens":-1,"total_tokens":-1}}`), false)
		if !ok || u.Availability != meta.UsagePartial || u.InputTokens == nil || *u.InputTokens != 0 || u.OutputTokens != nil || u.TotalTokens != nil {
			t.Fatalf("usage=%+v", u)
		}
	}
}
