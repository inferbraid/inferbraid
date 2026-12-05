package callerkeys

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	adminv1 "github.com/inferbraid/inferbraid/api/admin/v1"
	"github.com/inferbraid/inferbraid/internal/control/store/postgres"
)

func TestPostgresCallerKeyGenerationsAndRecreate(t *testing.T) {
	dsn := os.Getenv("INFERBRAID_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("INFERBRAID_TEST_POSTGRES_DSN is not configured")
	}
	ctx := t.Context()
	open := func() *Authority {
		t.Helper()
		st, err := postgres.OpenWithOptions(ctx, dsn, postgres.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close(context.Background()) })
		return NewAuthority(st)
	}
	a, b := open(), open()
	id, err := randomHex(8)
	if err != nil {
		t.Fatal(err)
	}
	namespace := "callerkeys-test-" + id
	t.Cleanup(func() {
		cleanup := context.Background()
		items, err := a.List(cleanup, namespace)
		if err != nil {
			t.Error(err)
			return
		}
		for _, item := range items {
			if err := a.Delete(cleanup, namespace, item.Meta.Name, item.Meta.Revision); err != nil {
				t.Error(err)
			}
		}
	})
	baseline, err := a.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const writes = 8
	results := make(chan error, writes)
	for i := range writes {
		go func() {
			writer := a
			if i%2 == 1 {
				writer = b
			}
			_, err := writer.Put(ctx, namespace, fmt.Sprintf("key-%d", i), adminv1.CallerKeyWrite{}, "", adminv1.Source{})
			results <- err
		}()
	}
	var last uint64
	for range writes {
		current, err := b.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if current.Generation < last {
			t.Fatalf("snapshot generation regressed: %d < %d", current.Generation, last)
		}
		last = current.Generation
		for _, key := range current.Keys {
			if key.Namespace != namespace {
				continue
			}
			revisionGeneration, err := strconv.ParseUint(strings.TrimPrefix(key.Revision, "ckv-"), 10, 64)
			if err != nil || revisionGeneration <= baseline.Generation || revisionGeneration > current.Generation {
				t.Fatalf("revision %q does not match snapshot generation %d", key.Revision, current.Generation)
			}
		}
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	after, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.Generation < baseline.Generation+writes {
		t.Fatalf("generation did not advance for all committed writes: %d -> %d", baseline.Generation, after.Generation)
	}
	first, err := a.Get(ctx, namespace, "key-0")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Delete(ctx, namespace, first.Meta.Name, first.Meta.Revision); err != nil {
		t.Fatal(err)
	}
	recreated, err := a.Put(ctx, namespace, first.Meta.Name, adminv1.CallerKeyWrite{}, "", adminv1.Source{})
	if err != nil {
		t.Fatal(err)
	}
	if recreated.Meta.Revision == first.Meta.Revision {
		t.Fatal("PostgreSQL reused a deleted key revision")
	}
	if err := b.Delete(ctx, namespace, first.Meta.Name, first.Meta.Revision); !errors.Is(err, ErrPreconditionMismatch) {
		t.Fatalf("stale revision returned %v, want a precondition mismatch", err)
	}
}
