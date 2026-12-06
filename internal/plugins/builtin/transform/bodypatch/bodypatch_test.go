package bodypatch_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/transform/bodypatch"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestBodyPatchAllowListAndUsageProtection(t *testing.T) {
	t.Parallel()
	inst, err := bodypatch.Factory{}.Create(context.Background(), []byte(`{
		"allowedFields":["temperature","text"],
		"set":{"temperature":0.2},
		"featureAffecting":true,
		"maxWindowBytes":128
	}`))
	if err != nil {
		t.Fatal(err)
	}
	tr := inst.(plugin.Transformer)
	res, err := tr.Transform(context.Background(), plugin.TransformInput{
		Stage: plugin.StagePreRoute,
		Body:  []byte(`{"temperature":0.7,"prompt":"hi"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rejected || res.Headers["x-inferbraid-reextract"] != "true" {
		t.Fatalf("unexpected %#v", res)
	}

	tokens := int64(3)
	usageEvent := &meta.ChatEvent{
		Type:  meta.ChatEventUsage,
		Usage: &meta.Usage{Availability: meta.UsageReported, OutputTokens: &tokens},
	}
	res, err = tr.Transform(context.Background(), plugin.TransformInput{
		Stage: plugin.StageResponse,
		Event: usageEvent,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Event == nil || res.Event.Usage == nil || *res.Event.Usage.OutputTokens != 3 {
		t.Fatalf("usage must remain untouched: %#v", res.Event)
	}
}

func TestUnauthorizedFieldAndWindow(t *testing.T) {
	t.Parallel()
	if _, err := (bodypatch.Factory{}).Create(context.Background(), []byte(`{
		"allowedFields":["usage"],"set":{"usage":{}}
	}`)); err == nil {
		t.Fatal("usage field must be forbidden")
	}
	inst, err := bodypatch.Factory{}.Create(context.Background(), []byte(`{
		"allowedFields":["text"],"set":{"text":"x"},"maxWindowBytes":4
	}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := inst.(plugin.Transformer).Transform(context.Background(), plugin.TransformInput{
		Stage: plugin.StageResponse,
		Event: &meta.ChatEvent{Type: meta.ChatEventContentDelta, Text: "too-long"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Rejected || res.RejectCode != "window_exceeded" {
		t.Fatalf("expected window rejection, got %#v", res)
	}
}
