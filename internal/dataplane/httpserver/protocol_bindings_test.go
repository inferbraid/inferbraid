package httpserver

import (
	"context"
	"errors"
	"testing"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestPreparedProtocolBindingStillChecksLiveRevocations(t *testing.T) {
	t.Parallel()

	entry := planv1.EntryMatch{EntryID: "chat", Namespace: "app", ProtocolMountID: "chat-protocol"}
	p := planv1.Plan{EntryMatches: []planv1.EntryMatch{entry}, Stages: []planv1.Stage{{
		MountID: entry.ProtocolMountID, Scope: "app/entry/chat", Namespace: "app",
		Category: string(plugin.CategoryProtocol), Stage: plugin.StageDecode,
		Carrier: string(plugin.RuntimeBuiltin), PluginName: "openai-chat", PluginVersion: "builtin-v1",
	}}}
	runtime := &Runtime{}
	if err := runtime.PrepareProtocolBindings(p); err == nil {
		t.Fatal("warmup accepted a mount without a checker")
	}
	revoked := errors.New("plugin revoked")
	var gateErr error
	runtime.ProtocolUses = map[string]func(context.Context) error{
		entry.ProtocolMountID: func(context.Context) error { return gateErr },
	}
	if err := runtime.PrepareProtocolBindings(p); err != nil {
		t.Fatal(err)
	}
	if err := runtime.checkProtocolUse(t.Context(), nil, entryProtocolBinding(entry)); err != nil {
		t.Fatal(err)
	}
	gateErr = revoked
	if err := runtime.checkProtocolUse(t.Context(), nil, entryProtocolBinding(entry)); !errors.Is(err, revoked) {
		t.Fatalf("prepared checker returned %v after revocation, want %v", err, revoked)
	}
	entry.ProtocolMountID = ""
	if err := runtime.checkProtocolUse(t.Context(), nil, entryProtocolBinding(entry)); err == nil {
		t.Fatal("prepared runtime accepted an unknown binding")
	}
}
