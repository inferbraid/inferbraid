package jsonpassthrough_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/jsonpassthrough"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestJSONPassthroughNoModelRequired(t *testing.T) {
	t.Parallel()
	inst, err := jsonpassthrough.Factory{}.Create(context.Background(), []byte(`{
		"method":"POST",
		"path":"/entry/custom/classify",
		"routeKey":"classify"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	metaOut, err := inst.(plugin.Decoder).Decode(context.Background(), []byte(`{"text":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	if metaOut.RouteKey != "classify" || metaOut.OperationID != "json.passthrough" {
		t.Fatalf("meta = %+v", metaOut)
	}
	if _, err := inst.(plugin.Decoder).Decode(context.Background(), []byte(`{`)); err == nil {
		t.Fatal("expected invalid JSON rejection")
	}
}
