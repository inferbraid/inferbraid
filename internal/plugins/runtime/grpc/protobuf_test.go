package grpccarrier

import (
	"testing"

	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
)

func TestProtobufRoutingMetadataExcludesAdapterExtensions(t *testing.T) {
	t.Parallel()
	estimate := int64(32)
	projected := protobufMeta(meta.RequestMeta{
		OperationID: "openai.chat", RouteKey: "chat", ResponseMode: "stream",
		RequiredCaps: []string{"sse"}, EstimatedIn: &estimate,
		ExplicitBudget: map[string]int64{"maxTokens": 64},
		Extensions: map[string]any{
			"routeKey": "must-not-override-the-route",
			"cacheKey": "local-adapter-only",
			"session":  map[string]string{"opaque": "not-exported"},
		},
	})
	want := &pluginv1.RequestMeta{
		OperationId: "openai.chat", RouteKey: "chat", ResponseMode: "stream",
		RequiredCapabilities: []string{"sse"}, EstimatedInputTokens: &estimate,
		ExplicitBudget: map[string]int64{"maxTokens": 64},
	}
	if !proto.Equal(projected, want) {
		t.Fatalf("wire metadata = %v, want the v1 routing allowlist %v", projected, want)
	}
}
