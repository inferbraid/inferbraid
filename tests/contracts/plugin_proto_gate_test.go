package contracts_test

import (
	"os"
	"testing"
)

// TestPluginProtobufContractGenerated is an explicit production gate: the
// external gRPC carrier must speak generated api/plugin/v1 Protobuf messages,
// not a hand-written JSON prototype. This environment's protoc 3.5 cannot
// parse the proto3 optional fields in plugin.proto, so the gate fails with the
// exact remediation instead of silently accepting the JSON carrier.
func TestPluginProtobufContractGenerated(t *testing.T) {
	t.Parallel()
	required := []string{
		"../../api/plugin/v1/plugin.pb.go",
		"../../api/plugin/v1/plugin_grpc.pb.go",
	}
	for _, path := range required {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("PROTOC GATE FAILED: generated Protobuf contract %s is missing. "+
				"Install the repository's fixed buf 1.47.2 toolchain (protoc >= 3.15 with proto3 optional support) "+
				"and run make check-api; the local hand-written JSON carrier is not a production contract.", path)
		}
	}
}
