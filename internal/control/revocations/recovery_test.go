package revocations_test

import (
	"bytes"
	"errors"
	"maps"
	"reflect"
	"testing"

	"github.com/inferbraid/inferbraid/internal/control/admin"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
)

func TestOfflineLedgerRejectsUnprovenHistory(t *testing.T) {
	ctx := t.Context()
	const group = "drill"
	point := revocations.RecoveryPoint{ReleaseGroup: group, Generation: "run-1", Watermark: 2}
	source := newMemoryStore()
	authority := revocations.NewAuthority(source)
	admin.AttachRevocationAudit(authority, source)
	authority.SetWatermarkAdvancer(release.NewCoordinator(group, source, nil).AdvanceRevocationWatermarkTx)
	clone := func(s *memoryStore) *memoryStore { return &memoryStore{objects: maps.Clone(s.objects)} }
	r := revocations.Request{ReleaseGroup: group, RequestID: "one", VersionID: "ns/k@1", Kind: revocations.KindCredential, CancelInFlight: true}
	if _, err := authority.RevokeWithActor(ctx, r, "alice"); err != nil {
		t.Fatal(err)
	}
	backup := clone(source)
	r.RequestID = "two"
	r.CancelInFlight = false
	if _, err := authority.RevokeWithActor(ctx, r, "alice"); err != nil {
		t.Fatal(err)
	}
	ledger, err := revocations.ReadOfflineLedger(ctx, source, point)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := revocations.ReadOfflineLedger(ctx, backup, point); !errors.Is(err, revocations.ErrStaleWatermark) {
		t.Fatalf("old source: %v", err)
	}
	old := point
	old.Watermark = 1
	oldLedger, err := revocations.ReadOfflineLedger(ctx, backup, old)
	if err != nil {
		t.Fatal(err)
	}
	reject := func(l *revocations.OfflineLedger, dst *memoryStore, p revocations.RecoveryPoint) {
		t.Helper()
		gate := release.NewCoordinator(group, dst, nil).AdvanceRevocationWatermarkTx
		before := clone(dst)
		if err := l.RestoreOffline(ctx, dst, p, gate); err == nil || !reflect.DeepEqual(before.objects, dst.objects) {
			t.Fatalf("expected rejection without mutation: %v", err)
		}
	}
	reject(oldLedger, clone(source), old)
	reject(nil, clone(backup), point)
	for _, p := range []revocations.RecoveryPoint{
		{ReleaseGroup: group, Generation: "run-2", Watermark: 2},
		{ReleaseGroup: "other", Generation: "run-1", Watermark: 2},
		{ReleaseGroup: group, Watermark: 2},
		old,
	} {
		reject(ledger, clone(backup), p)
	}
	for _, kind := range []string{"revocation_state", "revocation_audit", "release_group_state"} {
		broken := clone(source)
		for k := range broken.objects {
			if k.Kind == kind {
				delete(broken.objects, k)
				break
			}
		}
		if _, err := revocations.ReadOfflineLedger(ctx, broken, point); err == nil {
			t.Fatalf("accepted missing %s", kind)
		}
		reject(ledger, broken, point)
	}
	replace := func(s *memoryStore, kind, from, to string) {
		t.Helper()
		for k, obj := range s.objects {
			if k.Kind == kind && bytes.Contains(obj.Payload, []byte(from)) {
				obj.Payload = bytes.Replace(obj.Payload, []byte(from), []byte(to), 1)
				s.objects[k] = obj
				return
			}
		}
		t.Fatalf("missing fixture field %s", from)
	}
	// Same effective hard cancellation and identical audit, different original
	// command fingerprint. A View comparison alone cannot detect this fork.
	fork := clone(source)
	replace(fork, "revocation_state", `"CancelInFlight":false`, `"CancelInFlight":true`)
	if _, err := revocations.ReadOfflineLedger(ctx, fork, point); err != nil {
		t.Fatalf("invalid fork fixture: %v", err)
	}
	reject(ledger, fork, point)
	divergent := clone(backup)
	replace(divergent, "revocation_audit", "alice", "bob")
	reject(ledger, divergent, point)
	for _, tc := range []struct{ kind, from, to string }{
		{"revocation_state", `"CancelInFlight":false,`, ``},
		{"revocation_state", `"requests"`, `"missing"`},
		{"revocation_state", `"watermark":1`, `"watermark":2`},
		{"revocation_state", `"cancelInFlight":true`, `"cancelInFlight":false`},
		{"revocation_audit", "alice", ""},
		{"release_group_state", `"revocationWatermark":2`, `"revocationWatermark":1`},
	} {
		broken := clone(source)
		replace(broken, tc.kind, tc.from, tc.to)
		if _, err := revocations.ReadOfflineLedger(ctx, broken, point); err == nil {
			t.Fatalf("accepted corrupted %s", tc.from)
		}
		reject(ledger, broken, point)
	}
}
