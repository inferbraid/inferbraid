package anthropicmessages_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/anthropicmessages"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestAnthropicToolSSEPreservesCallIDs(t *testing.T) {
	t.Parallel()
	sse := []byte("data: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"lookup\"}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"q\\\"\"}}\n\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"input_tokens\":3,\"output_tokens\":2}}\n\n" +
		"data: {\"type\":\"message_stop\"}\n\n")
	events, err := anthropicmessages.ChatEventsFromAnthropicSSE(sse)
	if err != nil {
		t.Fatal(err)
	}
	if events[0].Type != meta.ChatEventToolCallStart || events[0].CallID != "toolu_1" || events[0].ToolName != "lookup" {
		t.Fatalf("start = %+v", events[0])
	}
	if events[1].Arguments != `{"q"` || events[1].CallID != "toolu_1" {
		t.Fatalf("delta = %+v", events[1])
	}
	if events[2].Reason != "tool_calls" {
		t.Fatalf("finish = %+v", events[2])
	}
}

func TestRejectMultiOutputBeforeSend(t *testing.T) {
	t.Parallel()
	inst, err := anthropicmessages.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = inst.(plugin.UpstreamEncoder).EncodeUpstream(context.Background(), plugin.ExecuteInput{
		Body: []byte(`{"model":"m","messages":[],"n":2}`),
	})
	if err == nil {
		t.Fatal("expected multi_output rejection")
	}
	if err := anthropicmessages.ValidateFamilyComboAgainstChat([]string{"messages", "multi_output"}); err == nil {
		t.Fatal("expected family combo rejection")
	}
}
