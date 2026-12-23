package telemetry_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/control/telemetry"
)

func openQueryStore(t *testing.T) *telemetry.SQLiteStore {
	t.Helper()
	store, err := telemetry.OpenSQLite(telemetry.SQLiteOptions{Path: filepath.Join(t.TempDir(), "query.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	return store
}

func TestQueryCallerKeyStatsWindowWhitelistAndScope(t *testing.T) {
	t.Parallel()
	store := openQueryStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	rows := []telemetry.RequestLogRow{
		{TSUnixMs: now.Add(-time.Hour).UnixMilli(), RequestID: "a", Namespace: "default", ReleaseGroup: "group-a", Subject: "caller-1", StatusCode: 200, TotalTokens: new(int64(9))},
		{TSUnixMs: now.Add(-2 * time.Hour).UnixMilli(), RequestID: "b", Namespace: "default", ReleaseGroup: "group-a", Subject: "caller-1", StatusCode: 503, TotalTokens: new(int64(3))},
		{TSUnixMs: now.Add(-3 * time.Hour).UnixMilli(), RequestID: "c", Namespace: "default", ReleaseGroup: "group-b", Subject: "caller-2", StatusCode: 200},
		{TSUnixMs: now.Add(-8 * 24 * time.Hour).UnixMilli(), RequestID: "d", Namespace: "default", ReleaseGroup: "group-a", Subject: "caller-3", StatusCode: 200},
	}
	if err := store.InsertBatch(context.Background(), rows); err != nil {
		t.Fatal(err)
	}
	for _, window := range []string{"", "24h", "7d", "30d"} {
		result, err := store.QueryCallerKeyStats(context.Background(), telemetry.CallerKeyStatsQuery{
			Window: window, ReleaseGroup: "group-a", Now: now,
		})
		if err != nil {
			t.Fatalf("window %q: %v", window, err)
		}
		if len(result.Items) == 0 || result.Items[0].Subject != "caller-1" ||
			result.Items[0].Requests != 2 || result.Items[0].Errors != 1 || result.Items[0].TotalTokens != 12 {
			t.Fatalf("window %q result = %#v", window, result)
		}
		if result.Items[0].LastSeenAt == "" {
			t.Errorf("window %q missing lastSeenAt: %#v", window, result)
		}
		for _, item := range result.Items {
			if item.Subject == "caller-2" {
				t.Fatalf("window %q leaked another release group: %#v", window, result)
			}
		}
	}
	result, err := store.QueryCallerKeyStats(context.Background(), telemetry.CallerKeyStatsQuery{
		Window: "30d", ReleaseGroup: "group-a", Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Window != "30d" || len(result.Items) != 2 {
		t.Fatalf("30d result = %#v", result)
	}
	week, err := store.QueryCallerKeyStats(context.Background(), telemetry.CallerKeyStatsQuery{
		Window: "7d", ReleaseGroup: "group-a", Now: now,
	})
	if err != nil || len(week.Items) != 1 {
		t.Fatalf("7d result = %#v, err = %v", week, err)
	}
	if _, err := store.QueryCallerKeyStats(context.Background(), telemetry.CallerKeyStatsQuery{Window: "1y"}); err == nil {
		t.Fatal("unsupported window must be rejected")
	}
}

func TestQueryOverviewLatencyTimeseriesAndTopRankings(t *testing.T) {
	t.Parallel()
	store := openQueryStore(t)
	now := time.Now().UTC().Truncate(time.Minute)
	from, to := now.Add(-2*time.Hour), now
	for i := range 5 {
		insertOverviewRow(t, store, telemetry.RequestLogRow{
			TSUnixMs:     from.Add(time.Duration(i) * time.Minute).UnixMilli(),
			RequestID:    "req-" + string(rune('a'+i)),
			Namespace:    "default",
			ReleaseGroup: "group-a",
			RouteKey:     "model-a",
			PoolID:       "pool-a",
			Subject:      "caller-1",
			StatusCode:   200,
			DurationMs:   int64(10 * (i + 1)),
			TTFTMs:       int64(2 * (i + 1)),
			TotalTokens:  new(int64(7)),
		})
	}
	// A row in another release group must never enter the authorized view.
	insertOverviewRow(t, store, telemetry.RequestLogRow{
		TSUnixMs: from.Add(30 * time.Minute).UnixMilli(), RequestID: "other",
		Namespace: "default", ReleaseGroup: "group-b", StatusCode: 500, DurationMs: 9999,
	})
	result, err := store.QueryOverview(context.Background(), telemetry.OverviewQuery{
		From: from, To: to, Namespace: "default", ReleaseGroup: "group-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.TotalRequests != 5 || result.Summary.AvgLatencyMs != 30 {
		t.Fatalf("summary = %#v", result.Summary)
	}
	if result.Latency == nil || !result.Latency.Exact || result.Latency.SampleSize != 5 ||
		result.Latency.P50LatencyMs != 30 || result.Latency.P95LatencyMs != 50 ||
		result.Latency.P50TtftMs != 6 || result.Latency.P95TtftMs != 10 {
		t.Fatalf("latency = %#v", result.Latency)
	}
	if len(result.Timeseries) == 0 || result.Timeseries[0].Requests != 5 || result.Timeseries[0].AvgLatencyMs != 30 {
		t.Fatalf("timeseries = %#v", result.Timeseries)
	}
	if len(result.TopModels) != 1 || result.TopModels[0].Key != "model-a" || result.TopModels[0].Requests != 5 ||
		len(result.TopSubjects) != 1 || result.TopSubjects[0].Key != "caller-1" ||
		len(result.TopPools) != 1 || result.TopPools[0].Key != "pool-a" {
		t.Fatalf("rankings = %#v / %#v / %#v", result.TopModels, result.TopSubjects, result.TopPools)
	}
	long, err := store.QueryOverview(context.Background(), telemetry.OverviewQuery{
		From: to.Add(-7 * 24 * time.Hour), To: to, Namespace: "default", ReleaseGroup: "group-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if long.Latency != nil {
		t.Fatalf("long window must omit percentile fields: %#v", long.Latency)
	}
	if long.Summary.TotalRequests != 5 || len(long.Timeseries) == 0 || len(long.TopModels) != 1 {
		t.Fatalf("long window must use minute rollup: %#v", long)
	}
}

func TestQueryLogsApplyReleaseGroupAndAttemptsSummary(t *testing.T) {
	t.Parallel()
	store := openQueryStore(t)
	now := time.Now().UTC()
	insertOverviewRow(t, store, telemetry.RequestLogRow{
		TSUnixMs: now.UnixMilli(), RequestID: "req-1", Namespace: "default", ReleaseGroup: "group-a",
		StatusCode: 502, Result: "failed", FailureKind: "upstream_failed",
		AttemptFailures: `[{"poolId":"pool-a","failureKind":"upstream_not_sent"},{"poolId":"pool-a","failureKind":"target_address_denied"}]`,
	})
	insertOverviewRow(t, store, telemetry.RequestLogRow{
		TSUnixMs: now.UnixMilli(), RequestID: "req-2", Namespace: "default", ReleaseGroup: "group-b", StatusCode: 200,
	})
	page, err := store.QueryLogs(context.Background(), telemetry.LogFilter{ReleaseGroup: "group-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].RequestID != "req-1" {
		t.Fatalf("page = %#v", page)
	}
	summary := page.Items[0].AttemptsSummary
	if summary.FailureCount != 2 || len(summary.FailureKinds) != 2 ||
		summary.FailureKinds[0] != "target_address_denied" {
		t.Fatalf("attemptsSummary = %#v", summary)
	}
	encoded, err := json.Marshal(page.Items[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"attemptsSummary"`) {
		t.Fatalf("log row has no stable attemptsSummary field: %s", encoded)
	}
}

func insertOverviewRow(t *testing.T, store *telemetry.SQLiteStore, row telemetry.RequestLogRow) {
	t.Helper()
	if err := store.InsertBatch(context.Background(), []telemetry.RequestLogRow{row}); err != nil {
		t.Fatal(err)
	}
}

func TestCommittedFailureDoesNotCountAsSuccess(t *testing.T) {
	store := openQueryStore(t)
	now := time.Now().UTC().Truncate(time.Minute)
	insertOverviewRow(t, store, telemetry.RequestLogRow{TSUnixMs: now.UnixMilli(), RequestID: "aborted", Namespace: "default", ReleaseGroup: "group-a", RouteKey: "model-a", PoolID: "pool-a", Subject: "caller-1", StatusCode: 200, Result: "stream_aborted", FailureKind: "stream_aborted"})
	for _, span := range []time.Duration{time.Hour, 7 * 24 * time.Hour} {
		got, err := store.QueryOverview(t.Context(), telemetry.OverviewQuery{From: now.Add(-span), To: now.Add(time.Minute), Namespace: "default", ReleaseGroup: "group-a"})
		if err != nil {
			t.Fatal(err)
		}
		if got.Summary.TotalRequests != 1 || got.Summary.SuccessRequests != 0 || got.Summary.Error5xx != 0 || len(got.Timeseries) != 1 || got.Timeseries[0].Errors != 1 || len(got.TopModels) != 1 || got.TopModels[0].Errors != 1 {
			t.Fatalf("span=%v overview=%+v", span, got)
		}
	}
}
