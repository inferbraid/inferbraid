package builtin_test

import (
	"context"
	"testing"

	"github.com/inferbraid/inferbraid/internal/plugins/builtin"
	"github.com/inferbraid/inferbraid/internal/plugins/builtin/upstream/httpexec"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

type transportHandle struct{}

func (transportHandle) Execute(context.Context, plugin.ExecuteInput) (plugin.ExecuteResult, error) {
	return plugin.ExecuteResult{}, nil
}

var _ httpexec.TransportHandle = transportHandle{}

func TestRegisterAll(t *testing.T) {
	t.Parallel()
	r := registry.New()
	if err := builtin.RegisterAll(r); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"api-key@builtin",
		"jwt@builtin",
		"forward-auth@builtin",
		"header-match@builtin",
		"weighted@builtin",
		"failover@builtin",
		"cel@builtin",
		"request-quota@builtin",
		"healthy@builtin",
		"least-request@builtin",
		"least-latency@builtin",
		"prefix-cache@builtin",
		"gpu-usage@builtin",
		"session-sticky@builtin",
		"pick@builtin",
		"header-inject@builtin",
		"body-patch@builtin",
		"passthrough@builtin",
		"openai-chat@builtin",
		"httpexec@builtin",
		"pdexec@builtin",
		"logobs@builtin",
		"prometheus@builtin",
		"otel-trace@builtin",
		"access-log@builtin",
		"http-batch-sink@builtin",
		"vllm@builtin",
		"sglang@builtin",
		"generic-prom@builtin",
	} {
		if _, ok := r.Get(key); !ok {
			t.Fatalf("missing %s", key)
		}
	}
}

func TestRegisterAllWithHostInterfacesInjectsTransport(t *testing.T) {
	t.Parallel()

	r := registry.New()
	if err := builtin.RegisterAllWithHost(r, builtin.HostInterfaces{HTTPTransport: transportHandle{}}); err != nil {
		t.Fatal(err)
	}
	factory, ok := r.Get("httpexec@builtin")
	if !ok {
		t.Fatal("missing httpexec")
	}
	instance, err := factory.Create(context.Background(), nil)
	if err != nil {
		t.Fatalf("warm httpexec: %v", err)
	}
	if err := instance.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}
