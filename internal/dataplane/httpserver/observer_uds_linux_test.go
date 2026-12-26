package httpserver_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/grpc"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	grpccarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type socketObserver struct {
	pluginv1.UnimplementedPluginInfoServer
	pluginv1.UnimplementedObserverServer
	observer plugin.Observer
}

func (*socketObserver) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "obs", Version: "v1", ImplementationId: "test/obs/1", Category: "observer", Runtime: "grpc", Stages: []string{plugin.StageConsumeEvents}, ContractVersion: capabilities.GRPCContract}, nil
}
func (*socketObserver) ValidateConfig(context.Context, *pluginv1.ValidateConfigRequest) (*pluginv1.ValidateConfigResponse, error) {
	return &pluginv1.ValidateConfigResponse{Ok: true}, nil
}
func (o *socketObserver) ConsumeEvents(ctx context.Context, b *pluginv1.EventBatch) (*pluginv1.EventAck, error) {
	if len(b.Events) != 1 {
		return &pluginv1.EventAck{}, nil
	}
	_, err := o.observer.ConsumeEvents(ctx, plugin.EventBatch{Events: []plugin.Event{{ID: b.Events[0].Id}}})
	return &pluginv1.EventAck{Accepted: 1}, err
}

func TestObserverIsolationUDS(t *testing.T) {
	runObserverIsolation(t, func(t *testing.T, o plugin.Observer) plugin.Observer {
		socket := filepath.Join(t.TempDir(), "obs.sock")
		var lc net.ListenConfig
		listener, err := lc.Listen(t.Context(), "unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		srv := grpc.NewServer()
		impl := &socketObserver{observer: o}
		pluginv1.RegisterPluginInfoServer(srv, impl)
		pluginv1.RegisterObserverServer(srv, impl)
		go func() { _ = srv.Serve(listener) }()
		t.Cleanup(srv.Stop)
		factory, err := grpccarrier.NewProtobufFactory(plugin.Manifest{Name: "obs", Version: "v1", ImplementationID: "test/obs/1", Category: plugin.CategoryObserver, Stages: []string{plugin.StageConsumeEvents}}, socket, uint32(os.Geteuid())) //nolint:gosec // Linux process UID
		if err != nil {
			t.Fatal(err)
		}
		inst, err := factory.Create(t.Context(), []byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = inst.Close(context.Background()) })
		return inst.(plugin.Observer)
	})
}
