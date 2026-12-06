package plugin_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"testing"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

func TestGovernanceAllowsOnlyOptionalSkipAndBoundsTimeout(t *testing.T) {
	t.Parallel()
	score := plugin.Manifest{
		Name: "score", Version: "v1", Category: plugin.CategoryL2,
		Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageScore},
	}
	if err := plugin.ValidateGovernance(score, plugin.StageScore, false, plugin.MountGovernance{
		FailurePolicy: plugin.FailurePolicySkip, TimeoutMillis: 250,
	}); err != nil {
		t.Fatalf("optional score skip: %v", err)
	}
	if err := plugin.ValidateGovernance(score, plugin.StageScore, true, plugin.MountGovernance{
		FailurePolicy: plugin.FailurePolicySkip,
	}); err == nil {
		t.Fatal("required score must not skip")
	}
	auth := plugin.Manifest{
		Name: "auth", Version: "v1", Category: plugin.CategoryAuth,
		Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageAuthenticate},
	}
	if err := plugin.ValidateGovernance(auth, plugin.StageAuthenticate, false, plugin.MountGovernance{
		FailurePolicy: plugin.FailurePolicySkip,
	}); err == nil {
		t.Fatal("authentication must be fail-closed")
	}
	if err := plugin.ValidateGovernance(score, plugin.StageScore, false, plugin.MountGovernance{
		TimeoutMillis: plugin.MaxTimeoutMillis + 1,
	}); err == nil {
		t.Fatal("unbounded timeout must be rejected")
	}
}

func TestProjectStageChecksCarrierCapabilitiesAndPermissions(t *testing.T) {
	t.Parallel()
	manifest := plugin.Manifest{
		Name: "score", Version: "v1", Category: plugin.CategoryL2,
		Runtime: plugin.RuntimeBuiltin, Stages: []string{plugin.StageScore},
		RequiredCapabilities: []string{"signals.v1"},
		Permissions:          []string{"signals.read"},
	}
	host := plugin.CapabilitySet{"signals.v1": "1"}
	if _, err := plugin.ProjectStage(manifest, plugin.StageScore, host, []string{"signals.read"}); err != nil {
		t.Fatalf("projection: %v", err)
	}
	if _, err := plugin.ProjectStage(manifest, plugin.StageScore, host, []string{"credentials.read"}); err == nil {
		t.Fatal("undeclared permission must be rejected")
	}
	if plugin.CarrierSupportsStage(plugin.RuntimeWASM, plugin.CategoryL1, plugin.StageFilter) {
		t.Fatal("WASM L1 Filter is not wired")
	}
	if plugin.CarrierSupportsStage(plugin.RuntimeGRPC, plugin.CategoryAuth, plugin.StageVerify) {
		t.Fatal("Auth Verify is not wired")
	}
	if plugin.CarrierSupportsStage(plugin.RuntimeBuiltin, plugin.CategoryAuth, plugin.StageEnrich) {
		t.Fatal("Auth Enrich is not wired")
	}
}

func TestCarrierStageRulesRejectUnknownAndCrossCategoryStages(t *testing.T) {
	t.Parallel()

	for _, carrier := range []plugin.Runtime{plugin.RuntimeBuiltin, plugin.RuntimeGRPC, plugin.RuntimeWASM, plugin.RuntimeCEL} {
		if !plugin.CarrierSupportsStage(carrier, plugin.CategoryL2, plugin.StageScore) {
			t.Errorf("%s must support L2 Score", carrier)
		}
		if plugin.CarrierSupportsStage(carrier, plugin.CategoryL2, "UnwiredStage") ||
			plugin.CarrierSupportsStage(carrier, plugin.CategoryL2, plugin.StageAuthenticate) {
			t.Errorf("%s permits an unknown or cross-category stage", carrier)
		}
	}
	if !plugin.CarrierSupportsStage(plugin.RuntimeGRPC, plugin.CategoryL1, plugin.StageReleaseLease) ||
		!plugin.CarrierSupportsStage(plugin.RuntimeWASM, plugin.CategoryTransform, plugin.StageResponse) {
		t.Fatal("declared SDK extension points were removed")
	}
}

func TestVersionRegistryIsImmutableAndDeleteProtected(t *testing.T) {
	t.Parallel()
	r := plugin.NewVersionRegistry()
	version := plugin.ImmutableVersion{
		Name: "score", Version: "v1", Implementation: "impl-1",
		Digest: plugin.DigestOf([]byte("one")),
	}
	if err := r.Register(version); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(version); err != nil {
		t.Fatalf("identical re-registration must be idempotent: %v", err)
	}
	changed := version
	changed.Digest = plugin.DigestOf([]byte("two"))
	if err := r.Register(changed); !errors.Is(err, plugin.ErrVersionChanged) {
		t.Fatalf("changed version error = %v", err)
	}
	if err := r.Acquire("score", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete("score", "v1"); !errors.Is(err, plugin.ErrVersionInUse) {
		t.Fatalf("delete in-use error = %v", err)
	}
	r.Release("score", "v1")
	if err := r.Delete("score", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(version); !errors.Is(err, plugin.ErrVersionRetired) {
		t.Fatalf("reuse retired key error = %v", err)
	}
}

func TestSignedArtifactUsesCryptographicVerification(t *testing.T) {
	t.Parallel()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	claims := plugin.SignedArtifactClaims{
		Name: "score", Version: "v1", Implementation: "impl-1",
		Digest: plugin.DigestOf([]byte("module")),
	}
	message, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signature := ed25519.Sign(priv, message)
	envelope := plugin.SignatureEnvelope{KeyID: "release-1", Algorithm: "ed25519", Signature: signature}
	verifier := plugin.ED25519Verifier{PublicKeys: map[string]ed25519.PublicKey{"release-1": pub}}
	if err := plugin.VerifySignedArtifact(context.Background(), verifier, envelope, claims); err != nil {
		t.Fatalf("valid signature: %v", err)
	}
	claims.Digest = plugin.DigestOf([]byte("other"))
	if err := plugin.VerifySignedArtifact(context.Background(), verifier, envelope, claims); err == nil {
		t.Fatal("digest swap must invalidate signature")
	}
	if err := plugin.VerifySignedArtifact(context.Background(), nil, envelope, claims); err == nil {
		t.Fatal("missing verifier must fail closed")
	}
}
