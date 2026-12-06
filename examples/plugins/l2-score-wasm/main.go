// Command l2-score-wasm writes a fixture WASM scorer artifact and prints the
// carrier config needed to mount it without Core source changes.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	wasmcarrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/wasm"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func main() {
	outDir := "."
	if len(os.Args) > 1 {
		outDir = os.Args[1]
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil { //nolint:gosec // example CLI output dir
		fatal(err)
	}
	mod := wasmcarrier.FixtureModule()
	path := filepath.Join(filepath.Clean(outDir), "l2-score.wasm")
	if err := os.WriteFile(path, mod, 0o600); err != nil { //nolint:gosec // example writes local artifact path
		fatal(err)
	}
	digest := wasmcarrier.DigestOf(mod)
	cfg := wasmcarrier.Config{
		Manifest: wasmcarrier.Manifest{
			Name:     "custom-kv-scorer",
			Version:  "v1",
			Category: string(plugin.CategoryL2),
			Stages:   []string{plugin.StageScore},
		},
		Artifact: wasmcarrier.Artifact{
			SourceURI:     path,
			Digest:        digest,
			SigningPolicy: wasmcarrier.SigningPolicyNone,
		},
		PoolSize: 4,
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cfg); err != nil {
		fatal(err)
	}
	fmt.Fprintf(os.Stderr, "wrote %s digest=%s\n", path, digest)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "l2-score-wasm: %v\n", err)
	os.Exit(1)
}
