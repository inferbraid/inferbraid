package callerkeys

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func recoveryDB(t *testing.T, path string) *sqlite.Store {
	t.Helper()
	s, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s
}

func backupKeys(t *testing.T, source *sqlite.Store, path string) *sqlite.Store {
	t.Helper()
	target := recoveryDB(t, path)
	rows, err := source.List(t.Context(), store.ListFilter{Kind: StoreKind})
	if err != nil {
		t.Fatal(err)
	}
	if err := target.Txn(t.Context(), func(tx store.Txn) error {
		for _, row := range rows {
			if err := tx.Put(t.Context(), row, ""); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return target
}

func mustPoint(t *testing.T, s store.Store) RecoveryPoint {
	t.Helper()
	point, err := ReadRecoveryPoint(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	return point
}

func createOfflineKey(t *testing.T, s store.Store, name string, enabled bool) string {
	t.Helper()
	res, err := NewAuthority(s).Put(t.Context(), "default", name, adminv1.CallerKeyWrite{Enabled: &enabled, Attrs: map[string]string{"test": "synthetic-only"}}, "", adminv1.Source{})
	if err != nil {
		t.Fatal(err)
	}
	return res.Meta.Revision
}

func TestOfflineConditionalDelete(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	source := recoveryDB(t, filepath.Join(dir, "source.db"))
	auth := NewAuthority(source)
	rev := createOfflineKey(t, source, "k1", true)
	path := filepath.Join(dir, "copy.db")
	copyDB := backupKeys(t, source, path)
	before := mustPoint(t, copyDB)
	if err := auth.Delete(ctx, "default", "k1", "wrong"); !errors.Is(err, ErrPreconditionMismatch) || mustPoint(t, source) != before {
		t.Fatal("failed conditional delete modified authority")
	}
	if err := auth.Delete(ctx, "default", "k1", rev); err != nil {
		t.Fatal(err)
	}
	head := mustPoint(t, source)
	if before.Generation != 2 || head.Generation != 3 {
		t.Fatal("unexpected generations")
	}
	marker, err := source.Snapshot(ctx, snapshotGenerationKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := RedactPayload(marker.Payload); ok || bytes.Contains(marker.Payload, []byte("synthetic-only")) || bytes.Contains(marker.Payload, []byte("k1")) {
		t.Fatal("receipt leaked into projection or retained metadata")
	}
	if _, err := auth.Get(ctx, "", ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("generation marker exposed")
	}
	if listed, err := auth.List(ctx, ""); err != nil || len(listed) != 0 {
		t.Fatal("receipt visible in listing")
	}
	for _, point := range []RecoveryPoint{{}, before, {Generation: head.Generation}, {Generation: head.Generation, Digest: before.Digest}} {
		if err := RestoreOffline(ctx, source, copyDB, point); err == nil || mustPoint(t, copyDB) != before {
			t.Fatal("invalid checkpoint accepted or changed copy")
		}
	}
	for _, mode := range []string{"fail", "ignore"} {
		broken := faultCopy{Store: copyDB, mode: mode}
		if err := RestoreOffline(ctx, source, broken, head); err == nil || mustPoint(t, copyDB) != before {
			t.Fatal("failed transaction did not roll back")
		}
	}
	if err := RestoreOffline(ctx, source, copyDB, head); err != nil {
		t.Fatal(err)
	}
	if err := copyDB.Close(ctx); err != nil {
		t.Fatal(err)
	}
	reopened := recoveryDB(t, path)
	if mustPoint(t, reopened) != head {
		t.Fatal("reopened state differs")
	}
	if err := RestoreOffline(ctx, source, reopened, head); err != nil {
		t.Fatal(err)
	}
	snap, err := NewAuthority(reopened).Snapshot(ctx)
	if err != nil || snap.Generation != 3 || len(snap.Keys) != 0 {
		t.Fatal("deleted key recovered")
	}
	if err := source.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := RestoreOffline(ctx, source, reopened, head); err == nil {
		t.Fatal("unavailable authority accepted on retry")
	}
}

// Fail the marker write after the deletion, or acknowledge it without writing.
// The second mode requires an independent readback inside the transaction.
type faultCopy struct {
	store.Store
	mode string
}
type faultTx struct {
	store.Txn
	store.Lister
	mode string
}

func (s faultCopy) Txn(ctx context.Context, fn func(store.Txn) error) error {
	return s.Store.Txn(ctx, func(tx store.Txn) error {
		return fn(faultTx{tx, tx.(store.Lister), s.mode})
	})
}
func (tx faultTx) Put(context.Context, store.Object, string) error {
	if tx.mode == "ignore" {
		return nil
	}
	return store.ErrConflict
}

func editRecoveryRow(t *testing.T, s store.Store, key store.Key, edit func(*store.Object)) {
	t.Helper()
	if err := s.Txn(t.Context(), func(tx store.Txn) error {
		row, err := tx.Get(t.Context(), key)
		if err != nil {
			return err
		}
		original := row.Revision
		edit(&row)
		return tx.Put(t.Context(), row, original)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOfflineRejectsUnprovenHistory(t *testing.T) {
	ctx := t.Context()
	for _, scenario := range []string{"missing-receipt", "recreated", "gap", "fork", "deleted-fork", "disabled-fork", "rollback"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			source := recoveryDB(t, filepath.Join(dir, "source.db"))
			rev := createOfflineKey(t, source, "k1", true)
			createOfflineKey(t, source, "disabled", false)
			backup := backupKeys(t, source, filepath.Join(dir, "copy.db"))
			auth := NewAuthority(source)
			if err := auth.Delete(ctx, "default", "k1", rev); err != nil {
				t.Fatal(err)
			}
			point := mustPoint(t, source)
			switch scenario {
			case "missing-receipt":
				editRecoveryRow(t, source, snapshotGenerationKey, func(o *store.Object) { o.Payload = []byte("{}") })
			case "recreated":
				createOfflineKey(t, source, "k1", true)
			case "gap":
				if err := auth.Delete(ctx, "default", "disabled", "ckv-3"); err != nil {
					t.Fatal(err)
				}
			case "fork":
				if err := NewAuthority(backup).Delete(ctx, "default", "disabled", "ckv-3"); err != nil {
					t.Fatal(err)
				}
			case "deleted-fork", "disabled-fork":
				name := "k1"
				if scenario == "disabled-fork" {
					name = "disabled"
				}
				editRecoveryRow(t, backup, store.Key{Kind: StoreKind, Namespace: "default", Name: name}, func(o *store.Object) {
					o.Payload = bytes.Replace(o.Payload, []byte("synthetic-only"), []byte("forked"), 1)
				})
			case "rollback":
				source, backup = backup, source
			}
			if scenario != "missing-receipt" {
				point = mustPoint(t, source)
			} else if _, err := ReadRecoveryPoint(ctx, source); err == nil {
				t.Fatal("ambiguous deletion without a receipt accepted")
			}
			before := mustPoint(t, backup)
			if scenario == "missing-receipt" {
				exact, err := ReadExactPoint(ctx, source)
				if err != nil || exact == point {
					t.Fatal("legacy marker not bound to exact state")
				}
				if err := RestoreOffline(ctx, source, backup, exact); err == nil || mustPoint(t, backup) != before {
					t.Fatal("exact comparison authorized cross-generation deletion")
				}
			}
			if err := RestoreOffline(ctx, source, backup, point); err == nil || mustPoint(t, backup) != before {
				t.Fatal("unproven history accepted or changed copy")
			}
		})
	}
}

func TestOfflineValidatesDisabledRows(t *testing.T) {
	for _, scenario := range []string{"bad-json", "hash", "identity", "revision", "ambiguous", "marker", "missing-marker"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			s := recoveryDB(t, filepath.Join(t.TempDir(), "keys.db"))
			createOfflineKey(t, s, "disabled", false)
			key := store.Key{Namespace: "default", Kind: StoreKind, Name: "disabled"}
			switch scenario {
			case "missing-marker":
				if err := s.Txn(ctx, func(tx store.Txn) error { return tx.Delete(ctx, snapshotGenerationKey, "2") }); err != nil {
					t.Fatal(err)
				}
			case "marker":
				editRecoveryRow(t, s, snapshotGenerationKey, func(o *store.Object) { o.Payload = []byte(`{"deleteV1":"invalid"}`) })
			default:
				editRecoveryRow(t, s, key, func(o *store.Object) {
					var rec storedRecord
					if err := json.Unmarshal(o.Payload, &rec); err != nil {
						t.Fatal(err)
					}
					switch scenario {
					case "bad-json":
						o.Payload = []byte("{")
						return
					case "ambiguous":
						o.Payload = append([]byte(`{"hash":"",`), o.Payload[1:]...)
						return
					case "hash":
						rec.Hash = ""
					case "identity":
						rec.CallerKey.Meta.Namespace = "other"
					case "revision":
						rec.CallerKey.Meta.Revision = "ckv-3"
						o.Revision = "ckv-3"
					}
					o.Payload, _ = json.Marshal(rec)
				})
			}
			if _, err := ReadExactPoint(ctx, s); err == nil {
				t.Fatal("invalid exact state accepted")
			}
			if _, err := ReadRecoveryPoint(ctx, s); err == nil {
				t.Fatal("invalid authority accepted")
			}
		})
	}
}

// Disabled keys never appear in the DP projection. Their deletion must still
// be applied and retained rows must match the independent authority exactly.
func TestOfflineDisabledDeletion(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	source := recoveryDB(t, filepath.Join(dir, "source.db"))
	createOfflineKey(t, source, "retained", false)
	rev := createOfflineKey(t, source, "removed", false)
	target := backupKeys(t, source, filepath.Join(dir, "copy.db"))
	if err := NewAuthority(source).Delete(ctx, "default", "removed", rev); err != nil {
		t.Fatal(err)
	}
	point := mustPoint(t, source)
	if err := RestoreOffline(ctx, source, target, point); err != nil {
		t.Fatal(err)
	}
	rows, err := NewAuthority(target).List(ctx, "")
	if err != nil || len(rows) != 1 || rows[0].Meta.Name != "retained" || rows[0].Spec.Enabled || mustPoint(t, target) != point {
		t.Fatal("disabled rows were not reconciled")
	}
}
