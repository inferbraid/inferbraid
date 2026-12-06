package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/credentials"
	"github.com/inferbraid/inferbraid/internal/control/revocations"
	"github.com/inferbraid/inferbraid/internal/control/store/sqlite"
	ctrlsync "github.com/inferbraid/inferbraid/internal/control/sync"
	"github.com/inferbraid/inferbraid/internal/dataplane/pipeline"
	"github.com/inferbraid/inferbraid/internal/plugins/registry"
	pluginruntime "github.com/inferbraid/inferbraid/internal/plugins/runtime"
)

func TestMergedRevocationRefreshRetriesAfterNack(t *testing.T) {
	st, err := sqlite.Open(filepath.Join(t.TempDir(), "merged-revocation-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	hub := ctrlsync.NewHub(st, []string{"sync/v1"})
	// With no authority, the initial refresh receives a real control NACK.
	rt, err := newMergedRuntime(t.Context(), "revocation-retry", hub, pluginruntime.NewHost(registry.New()),
		pipeline.New(), credentials.NewMemoryBindings(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.close(context.Background()) })
	if !rt.dp.RevocationsPending() {
		t.Fatal("NACK established freshness")
	}
	hub.SetRevocations(revocations.NewAuthority(st))
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	// This is deliberately below the lost-reply timeout: the NACK must
	// unblock the retry, even though no matching result arrived.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for rt.dp.RevocationsPending() {
		select {
		case <-ctx.Done():
			t.Fatal("refresh did not recover after the authority became available")
		case <-ticker.C:
			if err := rt.syncTick(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
}
