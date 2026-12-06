package runtime

import (
	"fmt"

	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	celcarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/cel"
	grpccarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
	wasmcarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/wasm"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// CarrierRegistration is a thin hook for mounting external carriers without
// changing Host/Prepare semantics in host.go.
type CarrierRegistration struct {
	Factory plugin.Factory
}

// RegisterGRPC adds an external gRPC/UDS plugin factory to the registry.
func RegisterGRPC(r *registry.Registry, cfg grpccarrier.FactoryConfig) error {
	if r == nil {
		return fmt.Errorf("plugin runtime: nil registry")
	}
	f, err := grpccarrier.NewFactory(cfg)
	if err != nil {
		return err
	}
	return r.Register(f)
}

// RegisterWASM adds a wazero WASM plugin factory to the registry.
func RegisterWASM(r *registry.Registry, cfg wasmcarrier.Config) error {
	if r == nil {
		return fmt.Errorf("plugin runtime: nil registry")
	}
	f, err := wasmcarrier.NewFactory(cfg)
	if err != nil {
		return err
	}
	return r.Register(f)
}

// RegisterCEL adds a CEL expression plugin factory to the registry.
func RegisterCEL(r *registry.Registry, cfg celcarrier.Config) error {
	if r == nil {
		return fmt.Errorf("plugin runtime: nil registry")
	}
	f, err := celcarrier.NewFactory(cfg)
	if err != nil {
		return err
	}
	return r.Register(f)
}
