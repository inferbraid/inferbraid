package contracts_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/anthropicmessages"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaichat"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaireponses"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/rerank"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestProtocolGoldenVectors(t *testing.T) {
	t.Parallel()
	var doc struct {
		Vectors []struct {
			Name          string               `json:"name"`
			Adapter       string               `json:"adapter"`
			Case          string               `json:"case"`
			SSE           string               `json:"sse"`
			Body          string               `json:"body"`
			Catalog       []protocol.ModelInfo `json:"catalog"`
			AllowedModels []string             `json:"allowedModels"`
			Features      []string             `json:"features"`
			Expect        map[string]any       `json:"expect"`
		} `json:"vectors"`
	}
	readJSON(t, "testdata/protocol/vectors.json", &doc)
	if len(doc.Vectors) == 0 {
		t.Fatal("expected protocol golden vectors")
	}
	for _, vector := range doc.Vectors {
		t.Run(vector.Name, func(t *testing.T) {
			t.Parallel()
			switch vector.Case {
			case "tool_stream":
				events, err := protocol.ChatEventsFromOpenAIToolSSE([]byte(vector.SSE))
				if err != nil {
					t.Fatal(err)
				}
				wantIDs := asStringSlice(t, vector.Expect["callIds"])
				wantDeltas := asStringSlice(t, vector.Expect["argumentDeltas"])
				var gotIDs, gotDeltas []string
				var finish string
				var ends bool
				for _, event := range events {
					switch event.Type {
					case meta.ChatEventToolCallStart:
						gotIDs = append(gotIDs, event.CallID)
					case meta.ChatEventToolArgumentDelta:
						gotDeltas = append(gotDeltas, event.Arguments)
					case meta.ChatEventFinishReason:
						finish = event.Reason
					case meta.ChatEventEnd:
						ends = true
					}
				}
				if !equalStrings(gotIDs, wantIDs) || !equalStrings(gotDeltas, wantDeltas) {
					t.Fatalf("ids/deltas = %#v %#v", gotIDs, gotDeltas)
				}
				if finish != vector.Expect["finishReason"] || ends != vector.Expect["ends"].(bool) {
					t.Fatalf("finish/end = %q %v", finish, ends)
				}
			case "models_list":
				allowed := vector.AllowedModels
				body, fetch, err := protocol.EncodeModelsList(protocol.ModelsListRequest{
					Catalog:       vector.Catalog,
					AllowedModels: &allowed,
				})
				if err != nil {
					t.Fatal(err)
				}
				if fetch != vector.Expect["upstreamFetch"].(bool) {
					t.Fatalf("upstreamFetch = %v", fetch)
				}
				var decoded struct {
					Data []struct {
						ID string `json:"id"`
					} `json:"data"`
				}
				if err := json.Unmarshal(body, &decoded); err != nil {
					t.Fatal(err)
				}
				want := asStringSlice(t, vector.Expect["ids"])
				got := make([]string, 0, len(decoded.Data))
				for _, item := range decoded.Data {
					got = append(got, item.ID)
				}
				if !equalStrings(got, want) {
					t.Fatalf("ids = %#v want %#v", got, want)
				}
				_, ok := openaichat.Factory{}.Operations().FindOperation("openai.models")
				if !ok {
					t.Fatal("openai-chat must declare GET /v1/models")
				}
			case "usage":
				switch vector.Adapter {
				case "openai-chat":
					inst, err := openaichat.Factory{}.Create(context.Background(), nil)
					if err != nil {
						t.Fatal(err)
					}
					got, err := inst.(plugin.UpstreamDecoder).DecodeUpstream(context.Background(), 200, nil, []byte(vector.Body))
					if err != nil {
						t.Fatal(err)
					}
					usage := got.Extensions["usage"].(meta.Usage)
					if string(usage.Availability) != vector.Expect["availability"].(string) {
						t.Fatalf("availability = %s", usage.Availability)
					}
					if usage.InputTokens == nil || *usage.InputTokens != int64(vector.Expect["inputTokens"].(float64)) {
						t.Fatalf("input = %#v", usage.InputTokens)
					}
					if vector.Expect["outputTokensAbsent"].(bool) && usage.OutputTokens != nil {
						t.Fatal("output tokens should be absent")
					}
				case "rerank":
					inst, err := rerank.Factory{}.Create(context.Background(), nil)
					if err != nil {
						t.Fatal(err)
					}
					metaOut, err := inst.(plugin.Decoder).Decode(context.Background(), []byte(
						`{"model":"r1","query":"q","documents":["a","b"]}`,
					))
					if err != nil {
						t.Fatal(err)
					}
					usage := metaOut.Extensions["usage"].(meta.Usage)
					if usage.Availability != meta.UsageNotApplicable {
						t.Fatalf("rerank must not invent tokens: %+v", usage)
					}
					if usage.InputTokens != nil || usage.OutputTokens != nil || usage.TotalTokens != nil {
						t.Fatalf("invented token fields: %+v", usage)
					}
				}
			case "state_validation_failure":
				inst, err := openaireponses.Factory{}.Create(context.Background(), nil)
				if err != nil {
					t.Fatal(err)
				}
				typed, ok := inst.(responsesInstance)
				if !ok {
					t.Fatal("openai-responses instance missing state ownership API")
				}
				store := protocol.NewMemoryStateStore()
				typed.WithStateStore(store)
				decision := typed.ValidateInputState(context.Background(), []byte(vector.Body), protocol.AuthScope{
					Namespace: "default", Domain: "responses", SubjectID: "user-1", RouteKey: "m",
				})
				if decision.OK != vector.Expect["ok"].(bool) ||
					decision.UpstreamIntent != vector.Expect["upstreamIntent"].(bool) ||
					decision.Deliver != vector.Expect["delivered"].(bool) {
					t.Fatalf("decision = %+v", decision)
				}
			case "feature_reject":
				err := anthropicmessages.ValidateFamilyComboAgainstChat(vector.Features)
				if vector.Expect["rejectBeforeSend"].(bool) && err == nil {
					t.Fatal("expected feature rejection before send")
				}
			default:
				t.Fatalf("unknown case %q", vector.Case)
			}
		})
	}
}

func TestResponsesRegistrationFailureZeroDelivery(t *testing.T) {
	t.Parallel()
	inst, err := openaireponses.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	typed, ok := inst.(responsesInstance)
	if !ok {
		t.Fatal("openai-responses instance missing state ownership API")
	}
	typed.WithStateStore(protocol.NewMemoryStateStore().WithRegisterFailure())
	decision := typed.PrepareOutputDelivery(context.Background(), "resp_new", "pool-a", "g1", protocol.AuthScope{
		Namespace: "default", Domain: "responses",
	}, time.Now().Add(time.Hour))
	if decision.Deliver || decision.UpstreamIntent || decision.OK {
		t.Fatalf("registration failure must block delivery: %+v", decision)
	}
}

// responsesInstance mirrors the exported methods used by golden vectors without
// exporting the concrete openairesponses type from that package.
type responsesInstance interface {
	WithStateStore(protocol.StateStore)
	ValidateInputState(context.Context, []byte, protocol.AuthScope) protocol.StateDecision
	PrepareOutputDelivery(context.Context, string, string, string, protocol.AuthScope, time.Time) protocol.StateDecision
}

func asStringSlice(t *testing.T, value any) []string {
	t.Helper()
	raw, ok := value.([]any)
	if !ok {
		t.Fatalf("expected string array, got %#v", value)
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		out = append(out, item.(string))
	}
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
