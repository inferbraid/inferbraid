package release_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	planv1 "github.com/inferbraid/inferbraid/api/plan/v1"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestReleaseStoreKeepsRevokedPluginOutOfReissuedRevision(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "release.db")
	st, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	const group = "test-release"
	coordinator, err := release.OpenCoordinator(ctx, group, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	submission := func(base, revision, namespace string) release.ReleaseRequest {
		t.Helper()
		p, err := (planv1.Plan{
			SchemaVersion: planv1.SchemaVersion, ReleaseGroup: group, Revision: revision,
			PluginVersions: []planv1.PinnedPluginVersion{{Namespace: namespace, Name: "weighted", Version: "builtin-v1"}},
		}).WithDigest()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return release.ReleaseRequest{
			ReleaseID: revision, BaseRevision: base, CandidateRevision: revision,
			PlanDigest: p.Digest, Plan: raw, WarmDeadline: time.Now().Add(time.Minute),
		}
	}
	original := submission("", "original", "first")
	if _, err := coordinator.BeginRelease(ctx, original); err != nil {
		t.Fatal(err)
	}
	authority := revocations.NewAuthority(st)
	authority.SetWatermarkAdvancer(coordinator.AdvanceRevocationWatermarkTx)
	if _, err := authority.Revoke(ctx, revocations.Request{
		RequestID: "revoke", ReleaseGroup: group, Kind: revocations.KindPlugin, VersionID: "first/weighted@builtin-v1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	coordinator, err = release.OpenCoordinator(ctx, group, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Historical retries are reads of the existing result, not a new release.
	if _, err := coordinator.BeginRelease(ctx, original); err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.BeginRelease(ctx, submission("original", "rollback", "first")); !errors.Is(err, revocations.ErrPlanVersionRevoked) {
		t.Fatalf("reissue error = %v, want revoked dependency", err)
	}
	snapshot := coordinator.Snapshot()
	if snapshot.CommittedRevision != "original" || len(snapshot.Releases) != 1 {
		t.Fatalf("revoked reissue modified durable release state: %+v", snapshot)
	}
	if _, err := coordinator.BeginRelease(ctx, submission("original", "unrelated", "second")); err != nil {
		t.Fatalf("same plugin name/version in another namespace: %v", err)
	}
}

func TestReleaseRejectsRevocationAdvanceAfterSnapshotAtZero(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "authority.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(ctx) })
	const group = "test-release"
	wrapped := &afterRevocationSnapshot{Store: st}
	coordinator, err := release.OpenCoordinator(ctx, group, wrapped, nil)
	if err != nil {
		t.Fatal(err)
	}
	authority := revocations.NewAuthority(st)
	authority.SetWatermarkAdvancer(coordinator.AdvanceRevocationWatermarkTx)
	wrapped.after = func() {
		_, err := authority.Revoke(ctx, revocations.Request{
			RequestID: "race", ReleaseGroup: group, Kind: revocations.KindPlugin, VersionID: "default/weighted@builtin-v1",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	request := release.ReleaseRequest{
		ReleaseID: "candidate", CandidateRevision: "new", PlanDigest: "test-digest",
		Plan:         []byte(`{"schemaVersion":"plan/v1","pluginVersions":[{"namespace":"default","name":"weighted","version":"builtin-v1"}]}`),
		WarmDeadline: time.Now().Add(time.Minute),
	}
	if _, err := coordinator.BeginRelease(ctx, request); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("release using the pre-revocation snapshot: %v", err)
	}
	if _, err := coordinator.BeginRelease(ctx, request); !errors.Is(err, revocations.ErrPlanVersionRevoked) {
		t.Fatalf("release retry after authoritative revocation: %v", err)
	}
	if len(coordinator.Snapshot().Releases) != 0 {
		t.Fatal("a release was recorded despite revocation")
	}
}

type afterRevocationSnapshot struct {
	store.Store
	after func()
}

func (s *afterRevocationSnapshot) Snapshot(ctx context.Context, key store.Key) (store.Object, error) {
	value, err := s.Store.Snapshot(ctx, key)
	if key.Kind == "revocation_state" && s.after != nil {
		after := s.after
		s.after = nil
		after()
	}
	return value, err
}
