package wasmcarrier

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestFixtureModuleDescribeAndScore(t *testing.T) {
	t.Parallel()
	mod := FixtureModule()
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.wasm")
	if err := os.WriteFile(path, mod, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := NewFactory(Config{
		Manifest: Manifest{
			Name:     "fixture",
			Version:  "v1",
			Category: string(plugin.CategoryL2),
			Stages:   []string{plugin.StageScore},
		},
		Artifact: Artifact{
			SourceURI:     path,
			Digest:        DigestOf(mod),
			SigningPolicy: SigningPolicyNone,
		},
		PoolSize: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	inst, err := f.Create(context.Background(), []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close(context.Background()) }()

	scorer := inst.(plugin.L2Scorer)
	out, err := scorer.Score(context.Background(), plugin.L2DecisionInput{
		PoolID: "p1",
		Candidates: []plugin.Candidate{
			{ID: "a"}, {ID: "b"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Fixture returns empty scores — missing score ≠ zero score.
	if len(out.Scores) != 0 {
		t.Fatalf("scores=%v want empty (missing)", out.Scores)
	}
}

func TestRejectsNetworkArtifact(t *testing.T) {
	t.Parallel()
	_, err := (&Artifact{
		SourceURI:     "https://example.com/p.wasm",
		Digest:        "sha256:dead",
		SigningPolicy: SigningPolicyNone,
	}).load()
	if err == nil {
		t.Fatal("expected network source rejection")
	}
}

func TestSigningPolicyRequired(t *testing.T) {
	t.Parallel()
	mod := FixtureModule()
	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.wasm")
	if err := os.WriteFile(path, mod, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := DigestOf(mod)
	_, err := (&Artifact{
		SourceURI:     path,
		Digest:        digest,
		SigningPolicy: SigningPolicyRequired,
	}).load()
	if err == nil {
		t.Fatal("expected missing signature rejection")
	}
	data, err := (&Artifact{
		SourceURI:     path,
		Digest:        digest,
		SigningPolicy: SigningPolicyRequired,
		Signature:     "signed:" + digest,
	}).load()
	if err != nil {
		t.Fatal(err)
	}
	if DigestOf(data) != digest {
		t.Fatal("digest changed")
	}
}
