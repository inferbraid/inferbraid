package app

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	dpkeys "github.com/inferbraid/inferbraid/internal/dataplane/callerkeys"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestLegacyDeleteColdStart(t *testing.T) {
	for _, keep := range []bool{true, false} {
		t.Run("keep-k2="+strconv.FormatBool(keep), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			dir, err := os.MkdirTemp("/tmp", "ib-old-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			open := func(name string) *sqlite.Store {
				st, err := sqlite.Open(filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = st.Close(context.Background()) })
				return st
			}
			source := open("source")
			put := func(name string) adminv1.CallerKeyWriteResponse {
				key, err := callerkeys.NewAuthority(source).Put(ctx, "default", name, adminv1.CallerKeyWrite{}, "", adminv1.Source{})
				if err != nil {
					t.Fatal(err)
				}
				return key
			}
			var k2 adminv1.CallerKeyWriteResponse
			if keep {
				k2 = put("k2")
			}
			k1 := put("k1")
			// Pre-receipt Delete updated the marker and removed the key atomically.
			marker := store.Key{Kind: callerkeys.StoreKind}
			if err := source.Txn(ctx, func(tx store.Txn) error {
				m, err := tx.Get(ctx, marker)
				if err != nil {
					return err
				}
				gen, err := strconv.Atoi(m.Revision)
				if err != nil {
					return err
				}
				if err := tx.Put(ctx, store.Object{Key: marker, Revision: strconv.Itoa(gen + 1), Payload: []byte("{}")}, m.Revision); err != nil {
					return err
				}
				return tx.Delete(ctx, store.Key{Namespace: "default", Kind: callerkeys.StoreKind, Name: "k1"}, k1.Meta.Revision)
			}); err != nil {
				t.Fatal(err)
			}
			if err := source.Close(ctx); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			file, err := root.ReadFile("source")
			if err != nil {
				t.Fatal(err)
			}
			if err = root.WriteFile("copy", file, 0o600); err != nil {
				t.Fatal(err)
			}
			source = open("source")
			target := open("copy")
			opt := ServeOptions{ReleaseGroup: "g", RecoveryGeneration: "upgrade", TLSCAFile: testutil.NewTestCertificates(t).CAPath, RecoverySocket: filepath.Join(dir, "s")}
			point, err := ReadRecoveryCheckpoint(ctx, source, "g", "upgrade", opt.TLSCAFile)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := recoveryProof(ctx, target, opt); err == nil {
				t.Fatal("missing witness")
			}
			l, err := (&net.ListenConfig{}).Listen(ctx, "unix", opt.RecoverySocket)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- ServeRecoveryWitness(ctx, l, source, point) }()
			proof, err := recoveryProof(ctx, target, opt)
			if witnessErr := <-done; witnessErr != nil || err != nil || !proof.enable(ctx, target, opt) {
				t.Fatalf("witness=%v proof=%v", witnessErr, err)
			}
			snap, err := callerkeys.NewAuthority(target).Snapshot(ctx)
			if err != nil || snap.Generation != point.State.Keys.Generation {
				t.Fatal("wrong generation after reopen")
			}
			view := dpkeys.NewView()
			view.Replace(snap, time.Now())
			if _, ok := view.Lookup("default", "chat", k1.Secret); ok || !view.Fresh() || k1.Secret == "" {
				t.Fatal("deleted key accepted or stale view")
			}
			if _, ok := view.Lookup("default", "chat", k2.Secret); ok != keep {
				t.Fatal("unexpected surviving key state")
			}
			if row, err := target.Snapshot(ctx, marker); err != nil || string(row.Payload) != "{}" {
				t.Fatal("legacy marker rewritten")
			}
		})
	}
}
