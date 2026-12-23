package anthropicmessages_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/anthropicmessages"
)

func TestNativeCapabilities(t *testing.T) {
	headers := http.Header{"Anthropic-Version": {"2023-06-01"}}
	body := []byte(`{"max_tokens":1,"messages":[{"role":"user","content":"hello"}],"stream":true,"tools":[{"name":"a","input_schema":{}}],"output_config":{"format":{"type":"json_schema","schema":{}}}}`)
	caps, err := anthropicmessages.NativeCapabilities(body, headers)
	if err != nil || !slices.Equal(caps, []string{"streaming", "tools", "tool_stream", "structured_output"}) {
		t.Fatalf("capabilities %v, %v", caps, err)
	}
	for _, h := range []http.Header{nil, {"Anthropic-Version": {"other"}}, {"Anthropic-Version": {"2023-06-01"}, "Anthropic-Beta": {"unsupported"}}} {
		if _, err := anthropicmessages.NativeCapabilities(body, h); err == nil {
			t.Fatalf("accepted headers %v", h)
		}
	}
}
