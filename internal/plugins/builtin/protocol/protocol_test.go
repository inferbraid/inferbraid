package protocol_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

func TestFilterVisibleModelsUnauthorizedEmptyGrant(t *testing.T) {
	t.Parallel()
	catalog := []protocol.ModelInfo{{ID: "a"}, {ID: "b"}}
	empty := []string{}
	got := protocol.FilterVisibleModels(catalog, &empty)
	if len(got) != 0 {
		t.Fatalf("empty allow list must grant no models: %#v", got)
	}
	body, fetch, err := protocol.EncodeModelsList(protocol.ModelsListRequest{
		Catalog:       catalog,
		AllowedModels: &empty,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fetch {
		t.Fatal("models list must never fetch upstream")
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	data := decoded["data"].([]any)
	if len(data) != 0 {
		t.Fatalf("encoded data = %#v", data)
	}
}

func TestChatToolStreamPreservesIDsIndexesFinish(t *testing.T) {
	t.Parallel()
	sse := []byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"fn\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"function\":{\"arguments\":\"{a\"}}]}}]}\n\n" +
		"data: {\"choices\":[{\"finish_reason\":\"tool_calls\"}]}\n\n" +
		"data: [DONE]\n\n")
	events, err := protocol.ChatEventsFromOpenAIToolSSE(sse)
	if err != nil {
		t.Fatal(err)
	}
	var sawStart, sawDelta, sawFinish, sawEnd bool
	for _, event := range events {
		switch event.Type {
		case meta.ChatEventToolCallStart:
			sawStart = true
			if event.CallID != "call_1" || event.BlockIndex != 1 || event.ToolName != "fn" {
				t.Fatalf("start = %+v", event)
			}
		case meta.ChatEventToolArgumentDelta:
			sawDelta = true
			if event.Arguments != "{a" || event.BlockIndex != 1 {
				t.Fatalf("delta = %+v", event)
			}
		case meta.ChatEventFinishReason:
			sawFinish = true
			if event.Reason != "tool_calls" {
				t.Fatalf("finish = %+v", event)
			}
		case meta.ChatEventEnd:
			sawEnd = true
		}
	}
	if !sawStart || !sawDelta || !sawFinish || !sawEnd {
		t.Fatalf("missing events: start=%v delta=%v finish=%v end=%v", sawStart, sawDelta, sawFinish, sawEnd)
	}
}

func TestValidateFamilyComboRejectsMissingFeature(t *testing.T) {
	t.Parallel()
	entry := protocol.OperationDecl{
		ID: "openai.chat", Family: "chat.v1", FamilyVersion: "1",
		Directions:       []string{protocol.DirectionFamilyToUpstream},
		RequiredFeatures: []string{"messages"},
		OptionalFeatures: []string{"tools", "tool_stream"},
	}
	upstream := protocol.OperationDecl{
		ID: "anthropic.messages", Family: "chat.v1", FamilyVersion: "1",
		Directions:       []string{protocol.DirectionFamilyToUpstream},
		RequiredFeatures: []string{"messages"},
		OptionalFeatures: []string{"tools", "tool_stream"},
	}
	err := protocol.ValidateFamilyCombo(protocol.FamilyCombo{
		Family: "chat.v1", FamilyVersion: "1",
		EntryOp: entry, UpstreamOp: upstream,
		Direction: protocol.DirectionFamilyToUpstream,
		Features:  []string{"messages", "multi_output"},
	})
	if err == nil {
		t.Fatal("expected multi_output rejection before send")
	}
}

func TestStateValidationFailureZeroUpstreamIntent(t *testing.T) {
	t.Parallel()
	store := protocol.NewMemoryStateStore().WithValidateFailure()
	store.Put(protocol.StateRef{
		OpaqueID: "resp_1", Domain: "responses", OwnerID: "pool-a", Generation: "g1",
		ExpiresAt: time.Now().Add(time.Hour),
	})
	decision := protocol.ValidateInputRef(context.Background(), store, protocol.StateRef{
		OpaqueID: "resp_1", Domain: "responses", OwnerID: "pool-a", Generation: "g1",
		ExpiresAt: time.Now().Add(time.Hour),
	}, protocol.AuthScope{Domain: "responses", Namespace: "default"})
	if decision.OK || decision.UpstreamIntent || decision.Deliver {
		t.Fatalf("validation failure must set zero upstream intent: %+v", decision)
	}
}

func TestRegisterFailureForbidsDelivery(t *testing.T) {
	t.Parallel()
	store := protocol.NewMemoryStateStore().WithRegisterFailure()
	decision := protocol.RegisterBeforeDelivery(context.Background(), store, protocol.StateRef{
		OpaqueID: "resp_new", Domain: "responses", OwnerID: "pool-a", Generation: "g2",
	})
	if decision.OK || decision.Deliver || decision.UpstreamIntent {
		t.Fatalf("registration failure must forbid delivery: %+v", decision)
	}
}

func TestPreserveEmbeddingOrderAndRerankIndexes(t *testing.T) {
	t.Parallel()
	body := []byte(`{"object":"list","data":[{"index":1,"embedding":[0.2]},{"index":0,"embedding":[0.1]}],"model":"m"}`)
	ordered, err := protocol.PreserveEmbeddingOrder(body)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Data []struct {
			Index int `json:"index"`
		} `json:"data"`
	}
	if err := json.Unmarshal(ordered, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Data[0].Index != 0 || decoded.Data[1].Index != 1 {
		t.Fatalf("order = %#v", decoded.Data)
	}
	rerank := []byte(`{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.1}]}`)
	if _, err := protocol.PreserveRerankIndexes(rerank, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := protocol.PreserveRerankIndexes(rerank, 1); err == nil {
		t.Fatal("expected out-of-range index rejection")
	}
}
