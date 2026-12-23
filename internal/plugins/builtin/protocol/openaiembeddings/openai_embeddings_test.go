package openaiembeddings_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/openaiembeddings"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestEmbeddingsPreserveOrder(t *testing.T) {
	t.Parallel()
	inst, err := openaiembeddings.Factory{}.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"object":"list","model":"m","data":[{"index":1,"embedding":[0.2]},{"index":0,"embedding":[0.1]}]}`)
	out, err := inst.(plugin.Encoder).Encode(context.Background(), 200, body)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Data[0].Index != 0 || decoded.Data[0].Embedding[0] != 0.1 {
		t.Fatalf("order broken: %#v", decoded.Data)
	}
}

func TestGatewayUsageAndIndexes(t *testing.T) {
	missing := openaiembeddings.Usage([]byte(`{}`))
	partial := openaiembeddings.Usage([]byte(`{"usage":{"total_tokens":0}}`))
	full := openaiembeddings.Usage([]byte(`{"usage":{"prompt_tokens":2,"total_tokens":2}}`))
	if missing.Availability != "missing" || missing.TotalTokens != nil || partial.Availability != "partial" || partial.InputTokens != nil || partial.TotalTokens == nil || *partial.TotalTokens != 0 || full.Availability != "reported" || full.Semantics != "cumulative" || full.OutputTokens != nil || full.InputTokens == nil || *full.InputTokens != 2 {
		t.Fatalf("usage %+v %+v %+v", missing, partial, full)
	}
	for _, data := range []string{
		`[{"embedding":[1]}]`,
		`[{"index":0,"embedding":[null]}]`,
		`[{"index":0,"embedding":[1]},{"index":0,"embedding":[1]}]`,
		`[{"index":0,"embedding":[1]},{"index":1,"embedding":[1,2]}]`,
	} {
		var rows []json.RawMessage
		if err := json.Unmarshal([]byte(data), &rows); err != nil {
			t.Fatal(err)
		}
		if _, err := openaiembeddings.OrderResponse([]byte(`{"data":`+data+`}`), len(rows), "m"); err == nil {
			t.Fatal(data)
		}
	}
}
