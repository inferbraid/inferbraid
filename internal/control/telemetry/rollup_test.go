package telemetry_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/inferbraid/inferbraid/internal/control/telemetry"
)

func TestSQLiteRollupUpsert(t *testing.T) {
	t.Parallel()
	store, err := telemetry.OpenSQLite(telemetry.SQLiteOptions{
		Path: filepath.Join(t.TempDir(), "rollup.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })

	row := telemetry.RequestLogRow{
		TSUnixMs:          1_700_000_000_000,
		RequestID:         "req-1",
		Namespace:         "default",
		RouteKey:          "gpt-4o",
		PoolID:            "pool-a",
		Subject:           "caller-1",
		StatusCode:        200,
		Result:            "completed",
		UsageAvailability: "reported",
		DurationMs:        50,
	}
	if err := store.InsertBatch(context.Background(), []telemetry.RequestLogRow{row, row}); err != nil {
		t.Fatal(err)
	}
	overview, err := store.QueryOverview(context.Background(), telemetry.OverviewQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if overview.Summary.TotalRequests != 2 {
		t.Fatalf("overview = %#v", overview.Summary)
	}
}
