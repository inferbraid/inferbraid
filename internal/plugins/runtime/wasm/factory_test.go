package wasmcarrier

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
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
	}).load(context.Background())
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
	artifact := Artifact{
		SourceURI:        path,
		Digest:           digest,
		SigningPolicy:    SigningPolicyRequired,
		Name:             "fixture",
		Version:          "v1",
		ImplementationID: "impl-1",
	}
	_, err := artifact.load(context.Background())
	if err == nil {
		t.Fatal("expected missing signature rejection")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	claims := plugin.SignedArtifactClaims{
		Name: artifact.Name, Version: artifact.Version,
		Implementation: artifact.ImplementationID, Digest: digest,
	}
	message, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(plugin.SignatureEnvelope{
		KeyID: "release-1", Algorithm: "ed25519", Signature: ed25519.Sign(priv, message),
	})
	if err != nil {
		t.Fatal(err)
	}
	artifact.Signature = string(envelope)
	artifact.Verifier = plugin.ED25519Verifier{PublicKeys: map[string]ed25519.PublicKey{"release-1": pub}}
	data, err := artifact.load(context.Background())
	if err != nil {
		t.Fatalf("valid signed artifact: %v", err)
	}
	if DigestOf(data) != digest {
		t.Fatal("digest changed")
	}
	tampered := artifact
	tampered.ImplementationID = "impl-2"
	if _, err := tampered.load(context.Background()); err == nil {
		t.Fatal("claim tampering must invalidate signature")
	}
}
