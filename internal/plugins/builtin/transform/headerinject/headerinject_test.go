package headerinject_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/transform/headerinject"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestHeaderInjectAllowList(t *testing.T) {
	t.Parallel()
	inst, err := headerinject.Factory{}.Create(context.Background(), []byte(`{
		"allowedHeaders":["x-request-id","x-trace"],
		"set":{"x-request-id":"r1"},
		"featureAffecting":true,
		"stages":["PreRoute","Upstream"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.Transformer).Transform(context.Background(), plugin.TransformInput{
		Stage:   plugin.StagePreRoute,
		Headers: map[string]string{"x-trace": "t"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rejected || res.Headers["x-request-id"] != "r1" {
		t.Fatalf("unexpected %#v", res)
	}
	if res.Headers["x-inferbraid-reextract"] != "true" {
		t.Fatal("feature-affecting PreRoute must signal re-extract")
	}
}

func TestUnauthorizedRewriteRejectedAtConfig(t *testing.T) {
	t.Parallel()
	if _, err := (headerinject.Factory{}).Create(context.Background(), []byte(`{
		"allowedHeaders":["x-ok"],
		"set":{"Authorization":"secret"}
	}`)); err == nil {
		t.Fatal("expected forbidden header rejection")
	}
	if _, err := (headerinject.Factory{}).Create(context.Background(), []byte(`{
		"allowedHeaders":["x-ok"],
		"set":{"x-not-allowed":"1"}
	}`)); err == nil {
		t.Fatal("expected non-allow-listed header rejection")
	}
}
