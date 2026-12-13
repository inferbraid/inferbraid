package revocations_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestReasonIsAuditContextNotRevocationIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := newMemoryStore()
	authority := revocations.NewAuthority(st)
	var details []revocations.AuditDetails
	authority.SetAuditDetailWriter(func(
		_ context.Context, _ store.Txn, _ revocations.Record, got revocations.AuditDetails,
	) error {
		details = append(details, got)
		return nil
	})

	first, err := authority.RevokeWithActor(ctx, revocations.Request{
		RequestID: "req-1", ReleaseGroup: "group-a",
		Kind: revocations.KindCredential, VersionID: "default/upstream@v1",
		Reason: "rotated",
	}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	// The same requestId with a different reason and actor is a replay, not a
	// conflicting revocation, so no new watermark or record is produced.
	replay, err := authority.RevokeWithActor(ctx, revocations.Request{
		RequestID: "req-1", ReleaseGroup: "group-a",
		Kind: revocations.KindCredential, VersionID: "default/upstream@v1",
		Reason: "different reason",
	}, "another-operator")
	if err != nil {
		t.Fatalf("replay with a different reason was not idempotent: %v", err)
	}
	if replay.Watermark != first.Watermark || replay.VersionID != first.VersionID {
		t.Fatalf("replay changed the fact: %+v vs %+v", replay, first)
	}
	snapshot, err := authority.Snapshot(ctx, "group-a")
	if err != nil || snapshot.Watermark != 1 || len(snapshot.Records) != 1 {
		t.Fatalf("snapshot = %+v err=%v", snapshot, err)
	}
	if len(details) != 2 || details[0].Actor != "operator" || details[0].Reason != "rotated" {
		t.Fatalf("audit details = %+v", details)
	}
	// The persisted request keeps its reason for later audit reads.
	object, err := st.Snapshot(ctx, store.Key{Namespace: "_system", Kind: "revocation_state", Name: "Z3JvdXAtYQ"})
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(object.Payload) || !strings.Contains(string(object.Payload), `"reason":"rotated"`) {
		t.Fatalf("persisted state lost the reason: %s", object.Payload)
	}
}

func TestLegacySetAuditorStillReceivesActor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	authority := revocations.NewAuthority(newMemoryStore())
	var actors []string
	authority.SetAuditor(func(
		_ context.Context, _ store.Txn, _ revocations.Record, actor string,
	) error {
		actors = append(actors, actor)
		return nil
	})
	if _, err := authority.RevokeWithActor(ctx, revocations.Request{
		RequestID: "req-1", ReleaseGroup: "group-a",
		Kind: revocations.KindPlugin, VersionID: "default/plugin@v1",
		Reason: "deprecated version",
	}, "operator"); err != nil {
		t.Fatal(err)
	}
	if len(actors) != 1 || actors[0] != "operator" {
		t.Fatalf("legacy auditor actors = %v", actors)
	}
}
