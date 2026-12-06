package passthrough_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin/protocol/passthrough"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestMountAcceptanceAndReplayGuard(t *testing.T) {
	t.Parallel()
	inst, err := passthrough.Factory{}.Create(context.Background(), []byte(`{
		"method":"POST",
		"path":"/custom/classify",
		"routeKey":"classify",
		"contentTypes":["application/json"],
		"allowStreamForward":false,
		"maxReplayBufferBytes":4
	}`))
	if err != nil {
		t.Fatal(err)
	}
	type mounter interface {
		AcceptMount(method, path, contentType string) bool
	}
	if !inst.(mounter).AcceptMount("POST", "/custom/classify", "application/json") {
		t.Fatal("expected mount acceptance")
	}
	if inst.(mounter).AcceptMount("GET", "/custom/classify", "application/json") {
		t.Fatal("method mismatch must reject mount")
	}
	id, err := inst.(plugin.Identifier).Identify(context.Background(), "POST", "/custom/classify")
	if err != nil || id != "passthrough.raw" {
		t.Fatalf("identify = %q %v", id, err)
	}
	_, _, err = inst.(plugin.UpstreamEncoder).EncodeUpstream(context.Background(), plugin.ExecuteInput{
		Body: []byte("too-large"),
	})
	if err == nil {
		t.Fatal("expected replay buffer rejection before send")
	}
}
