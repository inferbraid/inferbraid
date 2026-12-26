package grpccarrier

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"runtime"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestDeploymentApproval(t *testing.T) {
	f, err := NewProtobufFactory(plugin.Manifest{Name: "sample", Version: "1", ImplementationID: "sample/1", Category: plugin.CategoryL2, Stages: []string{plugin.StageScore}}, "/run/sample@1/rpc", 1234)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := f.Manifest()
	r := ReleaseManifest{Publisher: "example", Platform: "linux/" + runtime.GOARCH, Name: m.Name, Version: m.Version, ImplementationID: m.ImplementationID, Category: string(m.Category), Stages: m.Stages, Contract: m.ContractVersion, SchemaSHA256: sum(nil), ArtifactSHA256: sum([]byte("fixture")), Dependencies: []string{}, SupportedUntil: time.Now().Add(time.Hour)}
	scope := registry.MountScope{Resource: "pool/demo", MountID: "score", Namespace: "red", ReleaseGroup: "east", Stage: plugin.StageScore}
	sign := func(r ReleaseManifest) Installation {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return Installation{Publisher: r.Publisher, PublicKey: pub, Signature: ed25519.Sign(key, b), Manifest: b, ApprovedDigest: sum(b), PeerUID: 1234, Socket: f.endpoint.Address, Approvals: []MountApproval{{MountScope: scope, ConfigSHA256: sum(nil)}}}
	}
	good := sign(r)
	if err := f.BindInstallation(good); err != nil {
		t.Fatal(err)
	}
	if !f.ApprovesConfig(scope, nil) || !f.ApprovesDraft(scope, nil) || f.ApprovesDraft(scope, []byte("changed")) {
		t.Fatal("approved mount rejected")
	}
	for _, change := range []func(*registry.MountScope){
		func(s *registry.MountScope) { s.Namespace = "blue" },
		func(s *registry.MountScope) { s.ReleaseGroup = "west" },
		func(s *registry.MountScope) { s.Stage = plugin.StagePick },
		func(s *registry.MountScope) { s.MountID = "other" },
		func(s *registry.MountScope) { s.Resource = "pool/other" },
	} {
		bad := scope
		change(&bad)
		if f.ApprovesConfig(bad, nil) || f.ApprovesDraft(bad, nil) {
			t.Fatalf("scope escaped: %+v", bad)
		}
	}
	for name, mutate := range map[string]func(*Installation){
		"unscoped":  func(a *Installation) { a.Approvals = []MountApproval{{ConfigSHA256: sum(nil)}} },
		"missing":   func(a *Installation) { *a = Installation{} },
		"root":      func(a *Installation) { a.PublicKey = make([]byte, 32) },
		"signature": func(a *Installation) { a.Signature = nil },
		"publisher": func(a *Installation) { a.Publisher = "unapproved" },
		"digest":    func(a *Installation) { a.ApprovedDigest = sum(nil) },
		"uid":       func(a *Installation) { a.PeerUID = 0 },
		"socket":    func(a *Installation) { a.Socket = "/other" },
	} {
		a := good
		mutate(&a)
		if a.validate(f) == nil {
			t.Errorf("accepted %s", name)
		}
	}
	for name, mutate := range map[string]func(*ReleaseManifest){
		"expired":        func(m *ReleaseManifest) { m.SupportedUntil = time.Time{} },
		"dependency":     func(m *ReleaseManifest) { m.Dependencies = []string{"unknown"} },
		"schema":         func(m *ReleaseManifest) { m.SchemaSHA256 = "other" },
		"implementation": func(m *ReleaseManifest) { m.ImplementationID = "other" },
		"platform":       func(m *ReleaseManifest) { m.Platform = "other" },
		"contract":       func(m *ReleaseManifest) { m.Contract = "other" },
		"stages":         func(m *ReleaseManifest) { m.Stages = nil },
	} {
		bad := r
		mutate(&bad)
		if sign(bad).validate(f) == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestProtobufCallBound(t *testing.T) {
	i := &protobufInstance{slots: make(chan struct{}, 1), limits: Limits{DefaultDeadline: 10 * time.Millisecond}}
	calls := 0
	call := func(ctx context.Context, _ *int, _ ...grpc.CallOption) (*int, error) {
		calls++
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	i.slots <- struct{}{}
	if _, err := invokeProto(ctx, i, new(int), call); err == nil || calls != 0 {
		t.Fatal("overload reached server")
	}
	<-i.slots
	if _, err := invokeProto(ctx, i, new(int), call); err == nil || ctx.Err() != nil || calls != 1 || len(i.slots) != 0 {
		t.Fatal("deadline or slot leak")
	}
}
