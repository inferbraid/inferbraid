package telemetry

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestInsertBatchMinuteRollups(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		st, err := OpenSQLite(SQLiteOptions{Path: filepath.Join(t.TempDir(), "rollups.db")})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(context.Background())
		checkMinuteRollups(t, st, st.db)
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("INFERBRAID_ROLLUP_EMPTY_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("requires a separate disposable empty PostgreSQL database")
		}
		st, err := OpenPostgres(t.Context(), PostgresOptions{DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close(context.Background())
		checkMinuteRollups(t, st, st.db)
	})
}

func checkMinuteRollups(t *testing.T, st Store, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	if page, err := st.QueryLogs(ctx, LogFilter{Limit: 1}); err != nil || len(page.Items) != 0 {
		t.Fatal("expected an empty telemetry database", err)
	}
	const bucket = 1_700_000_040_000
	row := func(id string, status int, duration int64) RequestLogRow {
		return RequestLogRow{TSUnixMs: bucket + duration, RequestID: id, Namespace: "a", ReleaseGroup: "blue", RouteKey: "model", PoolID: "pool", Subject: "caller", StatusCode: status, DurationMs: duration, UsageAvailability: "missing"}
	}
	ok := row("ok", 200, 50)
	ok.UsageAvailability, ok.TTFTMs = "reported", 12
	ok.InputTokens, ok.OutputTokens, ok.TotalTokens = new(int64(3)), new(int64(5)), new(int64(8))
	aborted := row("aborted", 200, 40)
	aborted.Result, aborted.TTFTMs = "stream_aborted", 7
	aborted.UsageAvailability = "reported"
	aborted.InputTokens, aborted.OutputTokens, aborted.TotalTokens = new(int64(2)), new(int64(0)), new(int64(2))
	other := row("other", 200, 15)
	other.ReleaseGroup = "green"
	foreign := row("foreign", 403, 21)
	foreign.Namespace = "b"
	input := []RequestLogRow{ok, row("limited", 429, 20), row("unavailable", 503, 30), aborted, other, foreign}
	for _, batch := range [][]RequestLogRow{input[:2], input[2:]} {
		if err := st.InsertBatch(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	page, err := st.QueryLogs(ctx, LogFilter{})
	if err != nil || len(page.Items) != len(input) {
		t.Fatalf("detail count=%d err=%v", len(page.Items), err)
	}
	for i, got := range page.Items {
		want := input[len(input)-1-i]
		want.ID = got.ID
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("detail %s = %+v, want %+v", want.RequestID, got, want)
		}
	}

	// Read all counters, including sums and denominators hidden by averages.
	type counters struct {
		total, success, clientErrors, serverErrors int64
		input, output, tokens, reported, missing   int64
		duration, ttft, ttftCount                  int64
	}
	want := map[string]counters{
		"a/blue":  {total: 4, success: 1, clientErrors: 1, serverErrors: 1, input: 5, output: 5, tokens: 10, reported: 2, missing: 2, duration: 140, ttft: 19, ttftCount: 2},
		"a/green": {total: 1, success: 1, missing: 1, duration: 15},
		"b/blue":  {total: 1, clientErrors: 1, missing: 1, duration: 21},
	}
	rows, err := db.QueryContext(ctx, `
SELECT bucket_unix_ms, namespace, release_group, requests_total, requests_success, requests_4xx, requests_5xx,
       input_tokens_sum, output_tokens_sum, total_tokens_sum, reported_usage_count, missing_usage_count,
       duration_ms_sum, ttft_ms_sum, ttft_count
FROM `+rollupTable)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var minute int64
		var ns, group string
		var got counters
		if err := rows.Scan(&minute, &ns, &group, &got.total, &got.success, &got.clientErrors, &got.serverErrors,
			&got.input, &got.output, &got.tokens, &got.reported, &got.missing, &got.duration, &got.ttft, &got.ttftCount); err != nil {
			t.Fatal(err)
		}
		key := ns + "/" + group
		if expected, found := want[key]; !found || minute != bucket || got != expected {
			t.Fatalf("bucket %d scope %s = %+v, want %+v", minute, key, got, expected)
		}
		delete(want, key)
	}
	if err := rows.Err(); err != nil || len(want) > 0 {
		t.Fatalf("missing rollups=%v err=%v", want, err)
	}
}
