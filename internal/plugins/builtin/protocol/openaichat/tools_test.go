package openaichat_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaichat"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestToolStreamRoundTripAndFeatureReject(t *testing.T) {
	t.Parallel()
	inst, err := openaichat.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	type toolStream interface {
		DecodeToolStream(context.Context, []byte) ([]meta.ChatEvent, error)
		EncodeToolStream(context.Context, string, []meta.ChatEvent) ([]byte, error)
		ValidateBeforeSend([]byte) error
	}
	adapter := inst.(toolStream)

	sse := []byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_x\",\"type\":\"function\",\"function\":{\"name\":\"search\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{}\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"finish_reason\":\"tool_calls\"}]}\n\n" +
		"data: [DONE]\n\n")
	events, err := adapter.DecodeToolStream(context.Background(), sse)
	if err != nil {
		t.Fatal(err)
	}
	out, err := adapter.EncodeToolStream(context.Background(), "model", events)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, err := adapter.DecodeToolStream(context.Background(), out)
	if err != nil {
		t.Fatal(err)
	}
	if roundTrip[0].CallID != "call_x" || roundTrip[0].ToolName != "search" {
		t.Fatalf("round trip start = %+v", roundTrip[0])
	}

	if err := adapter.ValidateBeforeSend([]byte(`{"model":"m","messages":[],"n":2}`)); err == nil {
		t.Fatal("expected multi_output rejection before send")
	}
	if _, _, err := inst.(plugin.UpstreamEncoder).EncodeUpstream(context.Background(), plugin.ExecuteInput{
		Body: []byte(`{"model":"m","messages":[],"n":2}`),
	}); err == nil {
		t.Fatal("EncodeUpstream must reject unconvertible features")
	}
}

func TestIdentifyModelsList(t *testing.T) {
	t.Parallel()
	inst, err := openaichat.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	id, err := inst.(plugin.Identifier).Identify(context.Background(), "GET", "/v1/models")
	if err != nil || id != "openai.models" {
		t.Fatalf("identify models = %q %v", id, err)
	}
}
