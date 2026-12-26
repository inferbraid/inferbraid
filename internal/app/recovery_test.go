package app

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/callerkeys"
	"github.com/inferbraid/inferbraid/internal/control/release"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	"github.com/inferbraid/inferbraid/internal/testutil"
	"github.com/inferbraid/inferbraid/sdk/go/store"
)

func TestRecoveryColdStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	open := func() store.Store {
		st, err := sqlite.Open(filepath.Join(t.TempDir(), "store.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close(context.Background()) })
		return st
	}
	source, target := open(), open()
	opt := ServeOptions{ReleaseGroup: "g", TLSCAFile: testutil.NewTestCertificates(t).CAPath}
	if _, err := recoveryProof(ctx, target, opt); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRecoveryCheckpoint(ctx, source, "g", "generation", opt.TLSCAFile); err == nil {
		t.Fatal("empty source issued a checkpoint")
	}
	put := func(st store.Store) string {
		k, err := callerkeys.NewAuthority(st).Put(ctx, "default", "k1", adminv1.CallerKeyWrite{}, "", adminv1.Source{})
		if err != nil {
			t.Fatal(err)
		}
		return k.Meta.Revision
	}
	revision := put(source)
	put(target)
	if _, err := recoveryProof(ctx, target, opt); err == nil {
		t.Fatal("unwitnessed restart")
	}
	dir, err := os.MkdirTemp("/tmp", "ib-r4-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	opt.RecoverySocket = filepath.Join(dir, "s")
	opt.RecoveryGeneration = "epoch-2"
	capture := func() RecoveryCheckpoint {
		p, err := ReadRecoveryCheckpoint(ctx, source, "g", opt.RecoveryGeneration, opt.TLSCAFile)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	verify := func(st store.Store, p RecoveryCheckpoint, options ServeOptions, want bool) RecoveryCheckpoint {
		t.Helper()
		l, err := (&net.ListenConfig{}).Listen(ctx, "unix", opt.RecoverySocket)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- ServeRecoveryWitness(ctx, l, source, p) }()
		proof, err := recoveryProof(ctx, st, options)
		witnessErr := <-done
		if (err == nil) != want || want && witnessErr != nil {
			t.Fatalf("want proof=%t, witness=%v, proof=%v", want, witnessErr, err)
		}
		return proof
	}
	clone := func(filter store.ListFilter) store.Store {
		t.Helper()
		fork := open()
		rows, err := source.(store.Lister).List(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		if err = fork.Txn(ctx, func(tx store.Txn) error {
			for _, r := range rows {
				if err := tx.Put(ctx, r, ""); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return fork
	}
	replica := clone(store.ListFilter{})
	point := capture()
	verify(target, point, opt, false) // Same generation, different key material.
	bad := opt
	bad.TLSCAFile = testutil.NewTestCertificates(t).CAPath
	verify(replica, point, bad, false)
	bad = opt
	bad.RecoveryGeneration = "epoch-1"
	verify(replica, point, bad, false)
	bad = opt
	bad.ReleaseGroup = "other"
	verify(replica, point, bad, false)
	expired := point
	expired.Issued = time.Now().Add(-recoveryLifetime)
	verify(replica, expired, opt, false)
	if _, err := recoveryProof(ctx, replica, opt); err == nil {
		t.Fatal("missing witness accepted")
	}
	proof := verify(replica, point, opt, true)
	if !proof.enable(ctx, replica, opt) {
		t.Fatal("ordinary restart failed")
	}
	if _, err := recoveryProof(ctx, replica, opt); err == nil {
		t.Fatal("replayed one-use witness")
	}
	if err := callerkeys.NewAuthority(source).Delete(ctx, "default", "k1", revision); err != nil {
		t.Fatal(err)
	}
	verify(replica, point, opt, false) // Frozen source no longer matches the saved checkpoint.
	if err := callerkeys.NewAuthority(replica).Delete(ctx, "default", "k1", revision); err != nil {
		t.Fatal(err)
	}
	if proof.enable(ctx, replica, opt) {
		t.Fatal("target drift before enable")
	}
	verify(replica, point, opt, false)
	point = capture()
	verify(target, point, opt, false)
	revoke := func(st store.Store, id string) {
		a := revocations.NewAuthority(st)
		a.SetWatermarkAdvancer(release.NewCoordinator("g", st, nil).AdvanceRevocationWatermarkTx)
		if _, err := a.Revoke(ctx, revocations.Request{ReleaseGroup: "g", RequestID: id, Kind: revocations.KindCredential, VersionID: id}); err != nil {
			t.Fatal(err)
		}
	}
	revoke(source, "v1")
	verify(replica, point, opt, false)
	point = capture()
	verify(replica, point, opt, false)
	replica = clone(store.ListFilter{})
	verify(replica, point, opt, true)
	// Build a divergent ledger with identical CallerKey objects and watermark.
	fork := clone(store.ListFilter{Kind: callerkeys.StoreKind})
	revoke(fork, "fork")
	verify(fork, point, opt, false)
	if err = source.Close(ctx); err != nil {
		t.Fatal(err)
	}
	verify(replica, point, opt, false)
	if _, err = recoveryProof(ctx, source, ServeOptions{}); err == nil {
		t.Fatal("read failure treated as empty")
	}
}
