package httpserver_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"google.golang.org/grpc"

	pluginv1 "github.com/inferbraid/inferbraid/api/plugin/v1"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	grpccarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	"github.com/inferbraid/inferbraid/sdk/go/meta"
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
	wire := b.Events[0]
	event := plugin.Event{ID: wire.Id, RequestID: wire.RequestId}
	if err := json.Unmarshal(wire.PayloadJson, &event.Payload); err != nil {
		return nil, err
	}
	_, err := o.observer.ConsumeEvents(ctx, plugin.EventBatch{Events: []plugin.Event{event}})
	return &pluginv1.EventAck{Accepted: 1}, err
}

func TestObserverIsolationUDS(t *testing.T) {
	runObserverIsolation(t, newSocketObserver)
}

func newSocketObserver(t *testing.T, o plugin.Observer) plugin.Observer {
	t.Helper()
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
}

type sameNameAuth struct {
	allowingAuth
	domain string
}

func (a sameNameAuth) Authenticate(context.Context, plugin.AuthInput) (plugin.AuthResult, error) {
	return plugin.AuthResult{Subject: meta.Subject{ID: "shared-user", AuthDomain: "private-" + a.domain}}, nil
}

func TestObserverSharedDomainsUDS(t *testing.T) {
	host := &recordingObserver{events: make(chan plugin.Event, 20)}
	external := &recordingObserver{events: make(chan plugin.Event, 20)}
	socket := newSocketObserver(t, external)
	s := readinessServer(t, readinessOptions{observer: socket})
	s.HostObservers = []plugin.Observer{host}
	p, _ := s.Plan.Load()
	entry, stage := p.EntryMatches[0], p.Stages[1]
	p.EntryMatches = nil
	p.Stages = nil
	counts := map[string]int{"alpha": 8, "beta": 12}
	for ns := range counts {
		entry.Namespace, entry.Host, entry.AuthMountID = ns, ns+".example.test", "auth-"+ns
		stage.Namespace, stage.Scope, stage.MountID = ns, ns+"/entry/chat", "observer-"+ns
		p.EntryMatches = append(p.EntryMatches, entry)
		p.Stages = append(p.Stages, stage)
		s.Pipeline.Authenticators[entry.AuthMountID] = sameNameAuth{domain: ns}
		s.Observers[stage.MountID] = socket
	}
	s.Plan.Store(p)
	handler := s.Handler()
	var wg sync.WaitGroup
	for ns, n := range counts {
		for range n {
			wg.Go(func() {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ns+".example.test/gateway/v1/models", nil))
				if rec.Code != 200 {
					t.Errorf("status=%d", rec.Code)
				}
			})
		}
	}
	wg.Wait()
	waitForObserverDeliveries(t, s)
	if len(host.events) != 20 || len(external.events) != 20 || s.ObserverAckStats().Accepted != 40 {
		t.Fatalf("delivery mismatch: %+v", s.ObserverAckStats())
	}
	requests := make(map[string]any)
	for range 20 {
		event := <-host.events
		ns, _ := event.Payload["namespace"].(string)
		if event.Payload["subject"] != "shared-user" || counts[ns] <= 0 {
			t.Fatalf("unexpected host event: %v", event)
		}
		counts[ns]--
		requests[event.RequestID] = ns
	}
	for range 20 {
		event := <-external.events
		if _, ok := event.Payload["subject"]; ok || event.Payload["authDomain"] != nil || requests[event.RequestID] != event.Payload["namespace"] {
			t.Fatalf("unexpected external event: %v", event)
		}
		delete(requests, event.RequestID)
	}
}
