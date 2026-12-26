package full_test

import (
	"context"
	"path/filepath"
	"testing"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	host "github.com/inferbraid/inferbraid/internal/plugins/runtime"
	carrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestExternalSingleConfig(t *testing.T) {
	for _, mode := range []string{"observer", "admit"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			p := &testGovernancePlugin{mode: mode, version: "1", events: make(chan *pluginv1.Event, 1), socket: filepath.Join(t.TempDir(), "rpc")}
			serveGovernancePlugin(t, p.socket, p)
			d, err := p.Describe(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			f, err := carrier.NewProtobufFactory(plugin.Manifest{Name: d.Name, Version: d.Version, ImplementationID: d.ImplementationId, Category: plugin.Category(d.Category), Stages: d.Stages[:1]}, p.socket, 0)
			if err != nil {
				t.Fatal(err)
			}
			reg := registry.New()
			reg.MustRegister(f)
			h := host.NewHost(reg)
			defer h.Close(context.Background())
			spec := host.MountSpec{ID: "a", PluginKey: f.Manifest().Key(), Stage: d.Stages[0], Config: []byte("1")}
			snap, err := h.Prepare(ctx, host.Plan{Revision: "first", Mounts: []host.MountSpec{spec}})
			if err != nil {
				t.Fatal(err)
			}
			if err := h.Activate(snap); err != nil {
				t.Fatal(err)
			}
			other := spec
			other.ID = "b"
			other.Config = []byte("2")
			if _, err := h.Prepare(ctx, host.Plan{Revision: "conflict", Mounts: []host.MountSpec{spec, other}}); err == nil {
				t.Fatal("conflicting configuration accepted")
			}
			ref, err := h.Pin("a")
			if err != nil {
				t.Fatal(err)
			}
			defer ref.Release()
			call := plugin.CallContext{Mode: plugin.CallModeLive}
			if mode == "observer" {
				ack, err := ref.ConsumeEvents(ctx, call, plugin.EventBatch{Events: []plugin.Event{{Type: "example"}}})
				if err != nil || ack.Accepted != 1 {
					t.Fatal(ack, err)
				}
				return
			}
			result, err := ref.RequestAdmit(ctx, call, plugin.RequestAdmitInput{Subject: meta.Subject{ID: "full-user", AuthDomain: "domain-a"}, Attrs: meta.Attrs{"tier": "gold"}, IdempotencyKey: "old"})
			if err != nil || result.Lease.ID != "v1-1" {
				t.Fatal(result, err)
			}
		})
	}
}
