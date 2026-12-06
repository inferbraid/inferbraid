package openaichat_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaichat"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type chatDecoder interface {
	Decode(context.Context, []byte) (meta.RequestMeta, error)
}

func TestDecodeRequiresModel(t *testing.T) {
	t.Parallel()
	inst, err := openaichat.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dec, ok := inst.(chatDecoder)
	if !ok {
		t.Fatal("instance does not implement Decode")
	}
	m, err := dec.Decode(context.Background(), []byte(`{"model":"qwen","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if m.RouteKey != "qwen" || m.ResponseMode != "sse" {
		t.Fatalf("unexpected meta: %+v", m)
	}
	if m.Extensions["protocol"] != "openai-chat" || m.Extensions["wireFormat"] != "sse" {
		t.Fatalf("missing same-protocol metadata: %+v", m.Extensions)
	}
	_, err = dec.Decode(context.Background(), []byte(`{}`))
	if err == nil {
		t.Fatal("expected missing model error")
	}
}

func TestModelAliasAndStreamUsageInjection(t *testing.T) {
	t.Parallel()

	instance, err := openaichat.Factory{}.Create(context.Background(), []byte(`{
		"modelAliases":{"public-model":"provider-model"},
		"includeStreamUsage":true
	}`))
	if err != nil {
		t.Fatal(err)
	}
	encoder := instance.(plugin.UpstreamEncoder)
	body, _, err := encoder.EncodeUpstream(context.Background(), plugin.ExecuteInput{
		Body: []byte(`{"model":"public-model","stream":true}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "provider-model" {
		t.Fatalf("upstream model = %v", got["model"])
	}
	streamOptions := got["stream_options"].(map[string]any)
	if streamOptions["include_usage"] != true {
		t.Fatalf("stream options = %+v", streamOptions)
	}

	clientBody, err := instance.(plugin.Encoder).Encode(context.Background(), 200, []byte(
		`{"model":"provider-model","choices":[]}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(clientBody, &got); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "public-model" {
		t.Fatalf("client model = %v", got["model"])
	}
}

func TestDecodeUpstreamUsagePreservesZeroPartialAndMissing(t *testing.T) {
	t.Parallel()

	instance, err := openaichat.Factory{}.Create(context.Background(), []byte(`{
		"modelAliases":{"public-model":"provider-model"},
		"usageSemantics":"cumulative"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	decoder := instance.(plugin.UpstreamDecoder)

	got, err := decoder.DecodeUpstream(context.Background(), 200, nil, []byte(
		`{"model":"provider-model","usage":{"prompt_tokens":0,"total_tokens":3}}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	usage := got.Extensions["usage"].(meta.Usage)
	if usage.Availability != meta.UsagePartial || usage.InputTokens == nil || *usage.InputTokens != 0 {
		t.Fatalf("partial zero usage = %+v", usage)
	}
	if got.RouteKey != "public-model" || got.Extensions["upstreamModel"] != "provider-model" {
		t.Fatalf("alias metadata = %+v", got)
	}

	got, err = decoder.DecodeUpstream(context.Background(), 200, nil, []byte(
		`{"model":"provider-model","estimated_input_tokens":999}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	usage = got.Extensions["usage"].(meta.Usage)
	if usage.Availability != meta.UsageMissing || usage.InputTokens != nil {
		t.Fatalf("simulated tokens became production usage: %+v", usage)
	}
}

func TestDecodeUpstreamSSECumulativeAndIncremental(t *testing.T) {
	t.Parallel()

	body := []byte("data: {\"model\":\"provider-model\",\"usage\":{\"completion_tokens\":1}}\n\n" +
		"data: {\"model\":\"provider-model\",\"usage\":{\"completion_tokens\":2}}\n\n" +
		"data: [DONE]\n\n")

	for _, tt := range []struct {
		name      string
		semantics string
		want      int64
	}{
		{name: "cumulative keeps last", semantics: "cumulative", want: 2},
		{name: "incremental sums", semantics: "incremental", want: 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			instance, err := openaichat.Factory{}.Create(context.Background(), []byte(
				`{"usageSemantics":"`+tt.semantics+`","modelAliases":{"public-model":"provider-model"}}`,
			))
			if err != nil {
				t.Fatal(err)
			}
			got, err := instance.(plugin.UpstreamDecoder).DecodeUpstream(context.Background(), 200, map[string]string{
				"Content-Type": "text/event-stream",
			}, body)
			if err != nil {
				t.Fatal(err)
			}
			usage := got.Extensions["usage"].(meta.Usage)
			if usage.OutputTokens == nil || *usage.OutputTokens != tt.want {
				t.Fatalf("usage = %+v, want output %d", usage, tt.want)
			}
			if usage.Availability != meta.UsagePartial {
				t.Fatalf("availability = %q, want partial", usage.Availability)
			}
		})
	}
}

func TestBoundedJSONAndSSE(t *testing.T) {
	t.Parallel()

	instance, err := openaichat.Factory{}.Create(context.Background(), []byte(
		`{"maxJSONBytes":20,"maxSSEEventBytes":8}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := instance.(plugin.Decoder).Decode(context.Background(), []byte(
		`{"model":"this-is-too-long"}`,
	)); err == nil {
		t.Fatal("expected JSON size rejection")
	}
	if _, err := instance.(plugin.UpstreamDecoder).DecodeUpstream(context.Background(), 200, map[string]string{
		"Content-Type": "text/event-stream",
	}, []byte("data: {\"too\":\"large\"}\n\n")); err == nil {
		t.Fatal("expected SSE event size rejection")
	}
}
