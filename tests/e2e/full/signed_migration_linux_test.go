package full_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/app"
	"github.com/inferbraid/inferbraid/internal/plugins/capabilities"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	carrier "github.com/inferbraid/inferbraid/internal/plugins/runtime/grpc"
)

// Signed registrations deliberately have no listeners. Old pins must fail
// before dialing. The split fixture separately exercises signed execution.
func TestExternalSignedCatalogMigration(t *testing.T) {
	if os.Getenv("IB_TEST_INSTALL") != "1" {
		t.Skip("isolated Linux fixture only")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.MkdirTemp("/run", "upgrade-")
	check(err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	check(err)
	image, err := os.ReadFile("/proc/self/exe")
	check(err)
	digest := func(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
	catalog := make([]map[string]any, 0, 2)
	approvals := map[string]carrier.Installation{}
	for _, spec := range []struct {
		name, impl, category, resource, mount, stage, config string
		stages                                               []string
		uid                                                  uint32
	}{
		{"demo-pools", "example/pool-policy/1", "l1", "route/chat/mock-gpt", "route-mock-gpt-match", "Match", `{"endpoint":"pool-b"}`, []string{"Match", "Filter"}, 19041},
		{"demo-score", "example/scorer/1", "l2", "pool/pool-a", "pool-a-filter", "Filter", `{"endpoint":"excluded"}`, []string{"Filter", "Score"}, 19042},
	} {
		id := spec.name + "@v1"
		socket := filepath.Join(root, id, "rpc")
		catalog = append(catalog, map[string]any{"name": spec.name, "version": "v1", "implementationId": spec.impl, "category": spec.category, "stages": spec.stages, "socket": socket, "peerUid": spec.uid})
		r := carrier.ReleaseManifest{Publisher: "example", Platform: "linux/" + runtime.GOARCH, Name: spec.name, Version: "v1", ImplementationID: spec.impl, Category: spec.category, Contract: capabilities.GRPCContract, SchemaSHA256: digest(nil), ArtifactSHA256: digest(image), Stages: spec.stages, Dependencies: []string{}, SupportedUntil: time.Now().Add(time.Hour)}
		raw, err := json.Marshal(r)
		check(err)
		scope := registry.MountScope{Namespace: "default", ReleaseGroup: fullGroup, Resource: spec.resource, MountID: spec.mount, Stage: spec.stage}
		approvals[id] = carrier.Installation{Publisher: r.Publisher, PublicKey: pub, Manifest: raw, Signature: ed25519.Sign(key, raw), ApprovedDigest: digest(raw), Socket: socket, PeerUID: spec.uid, Approvals: []carrier.MountApproval{{MountScope: scope, ConfigSHA256: digest([]byte(spec.config))}}}
	}
	write := func(name string, v any) string {
		raw, err := json.Marshal(v)
		check(err)
		path := filepath.Join(root, name)
		check(os.WriteFile(path, raw, 0o600))
		return path
	}
	catalogFile, proof := write("catalog", catalog), write("approval", approvals)
	runScorerMigration(t, func(opt *app.ServeOptions) { opt.PluginCatalogFile = catalogFile; opt.PluginTrustFile = proof })
}
