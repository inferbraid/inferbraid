package telemetry

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"
)

func TestOverviewWindow(t *testing.T) {
	t.Run("SQLite", func(t *testing.T) {
		s, err := OpenSQLite(SQLiteOptions{Path: filepath.Join(t.TempDir(), "overview.db")})
		if err != nil {
			t.Fatal(err)
		}
		checkOverviewWindow(t, s, s.db, nil)
	})
	t.Run("Postgres", func(t *testing.T) {
		dsn := os.Getenv("INFERBRAID_TEST_TELEMETRY_POSTGRES_DSN")
		if dsn == "" {
			t.Skip("requires a disposable telemetry PostgreSQL database")
		}
		s, err := OpenPostgres(t.Context(), PostgresOptions{DSN: dsn})
		if err != nil {
			t.Fatal(err)
		}
		checkOverviewWindow(t, s, s.db, postgresPlaceholders)
	})
}

func checkOverviewWindow(t *testing.T, s Store, db *sql.DB, bind rebind) {
	ctx := t.Context()
	defer s.Close(ctx)
	start := time.Date(2026, 12, 26, 15, 39, 0, 0, time.UTC)
	const day = 24 * time.Hour
	const ms = time.Millisecond
	for _, tc := range []struct {
		name         string
		offset, span time.Duration
	}{
		{"exact", 23540 * ms, day}, {"over", 23540 * ms, day + ms}, {"partial", 23540 * ms, 25 * time.Hour},
		{"aligned", 0, 25 * time.Hour}, {"fullLast", 0, 25*time.Hour - ms},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from := start.Add(tc.offset)
			to := from.Add(tc.span)
			ns := rand.Text()
			q := OverviewQuery{From: from, To: to, Namespace: ns, ReleaseGroup: "g"}
			row := func(at time.Time) RequestLogRow {
				return RequestLogRow{
					TSUnixMs: at.UnixMilli(), Namespace: ns, ReleaseGroup: "g",
					RouteKey: "route", PoolID: "pool", Subject: "caller", StatusCode: 200,
					DurationMs: 10, TTFTMs: 2, UsageAvailability: "reported",
					InputTokens: new(int64(3)), OutputTokens: new(int64(4)), TotalTokens: new(int64(7)),
				}
			}
			a, b, c, d := row(from), row(from.Add(time.Hour)), row(from.Add(time.Hour)), row(to)
			b.StatusCode = 400
			c.StatusCode = 503
			d.FailureKind = "stream_aborted"
			d.DurationMs, d.TTFTMs = 31, 0
			d.InputTokens, d.OutputTokens, d.TotalTokens, d.UsageAvailability = nil, nil, nil, "missing"
			before, after := row(from.Add(-ms)), row(to.Add(ms))
			before.RouteKey, after.RouteKey = "before", "after"
			after.DurationMs = 500
			rows := make([]RequestLogRow, 0, 12)
			rows = append(rows, a, b, c, d, before, after)
			for _, r := range []RequestLogRow{a, b, d} {
				r.Namespace = "other-" + ns
				rows = append(rows, r)
				r.Namespace, r.ReleaseGroup = ns, "other"
				rows = append(rows, r)
			}
			if err := s.InsertBatch(ctx, rows); err != nil {
				t.Fatal(err)
			}
			logs, err := s.QueryLogs(ctx, LogFilter{From: from, To: to, Namespace: ns, ReleaseGroup: "g"})
			if err != nil || len(logs.Items) != 4 {
				t.Fatalf("logs=%d err=%v", len(logs.Items), err)
			}
			got, err := s.QueryOverview(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			want := OverviewSummary{
				TotalRequests: 4, SuccessRequests: 1, Error4xx: 1, Error5xx: 1,
				InputTokens: 9, OutputTokens: 12, TotalTokens: 21,
				ReportedUsageCount: 3, MissingUsageCount: 1, AvgLatencyMs: 15, AvgTtftMs: 2,
			}
			if got.Summary != want || (got.Latency != nil) != (tc.span <= day) {
				t.Errorf("summary=%+v latency=%+v", got.Summary, got.Latency)
			}
			for key, items := range map[string][]OverviewTopEntry{"route": got.TopModels, "pool": got.TopPools, "caller": got.TopSubjects} {
				if !reflect.DeepEqual(items, []OverviewTopEntry{{Key: key, Requests: 4, Errors: 3, TotalTokens: 21, AvgLatencyMs: 15}}) {
					t.Errorf("%s=%+v", key, items)
				}
			}
			if tc.span > day {
				wantSeries := []TimeseriesPoint{
					{TS: from.UnixMilli(), Requests: 3, Errors: 2, InputTokens: 9, OutputTokens: 12, AvgLatencyMs: 10, AvgTtftMs: 2},
					{TS: from.Add(day).UnixMilli(), Requests: 1, Errors: 1, AvgLatencyMs: 31},
				}
				if !reflect.DeepEqual(got.Timeseries, wantSeries) {
					t.Errorf("series=%+v", got.Timeseries)
				}
			}
		})
	}

	t.Run("cutoff", func(t *testing.T) {
		ns := rand.Text()
		first := start.Add(time.Hour + 24540*ms)
		rows := []RequestLogRow{
			{TSUnixMs: first.UnixMilli(), Namespace: ns, StatusCode: 200},
			{TSUnixMs: first.Add(ms).UnixMilli(), Namespace: ns, StatusCode: 200},
		}
		if err := s.InsertBatch(ctx, rows); err != nil {
			t.Fatal(err)
		}
		for _, span := range []time.Duration{day, 25 * time.Hour} {
			for _, tc := range []struct {
				from time.Time
				want int64
			}{
				{first.Add(-time.Second - span), 0},
				{first.Add(3*time.Second - span), 2},
				{first.Add(ms), 1},
			} {
				got, err := s.QueryOverview(ctx, OverviewQuery{From: tc.from, To: tc.from.Add(span), Namespace: ns})
				if err != nil || got.Summary.TotalRequests != tc.want {
					t.Errorf("from=%v span=%v got=%d want=%d err=%v", tc.from, span, got.Summary.TotalRequests, tc.want, err)
				}
				if tc.want == 0 && (got.Summary.AvgLatencyMs != 0 || got.Summary.AvgTtftMs != 0) {
					t.Errorf("nonzero mean for empty window: %+v", got.Summary)
				}
				if tc.want == 0 && len(got.TopModels)+len(got.TopSubjects)+len(got.TopPools)+len(got.Timeseries) != 0 {
					t.Errorf("out-of-window rows in empty overview: %+v", got)
				}
			}
		}
	})
	for _, tc := range []struct {
		name          string
		offset        time.Duration
		samples       [][2]int64
		latency, ttft int64
	}{
		{"halfEdge", 0, [][2]int64{{1, 1}, {2, 2}}, 1, 1},
		{"halfInterior", time.Minute, [][2]int64{{1, 1}, {2, 2}}, 1, 1},
		{"zeroDuration", 0, [][2]int64{{0, 0}, {5, 5}}, 2, 5},
		{"noTTFT", 0, [][2]int64{{3, 0}, {4, 0}}, 3, 0},
		{"wide", 0, [][2]int64{{1 << 32, 1 << 32}, {1<<32 + 1, 1<<32 + 1}}, 1 << 32, 1 << 32},
	} {
		t.Run("mean/"+tc.name, func(t *testing.T) {
			from := start.Add(30 * time.Second)
			ns := rand.Text()
			rows := make([]RequestLogRow, 0, len(tc.samples))
			for _, sample := range tc.samples {
				rows = append(rows, RequestLogRow{TSUnixMs: from.Add(tc.offset).UnixMilli(), Namespace: ns, StatusCode: 200, Subject: "a", RouteKey: "model", PoolID: "pool", DurationMs: sample[0], TTFTMs: sample[1]})
			}
			if err := s.InsertBatch(ctx, rows); err != nil {
				t.Fatal(err)
			}
			for _, span := range []time.Duration{day, 25 * time.Hour} {
				got, err := s.QueryOverview(ctx, OverviewQuery{Namespace: ns, From: from, To: from.Add(span)})
				if err != nil {
					t.Errorf("%v: %v", span, err)
					continue
				}
				if got.Summary.TotalRequests != 2 || got.Summary.AvgLatencyMs != tc.latency || got.Summary.AvgTtftMs != tc.ttft ||
					len(got.Timeseries) != 1 || got.Timeseries[0].AvgLatencyMs != tc.latency || got.Timeseries[0].AvgTtftMs != tc.ttft {
					t.Errorf("%v: summary=%+v series=%+v", span, got.Summary, got.Timeseries)
				}
				for key, items := range map[string][]OverviewTopEntry{"model": got.TopModels, "a": got.TopSubjects, "pool": got.TopPools} {
					if len(items) != 1 || items[0].Key != key || items[0].AvgLatencyMs != tc.latency {
						t.Errorf("%v: %s=%+v", span, key, items)
					}
				}
			}
		})
	}
	t.Run("internalDay", func(t *testing.T) {
		ns := rand.Text()
		from := start.Add(30 * time.Second)
		next := from.Add(day)
		// A complete rollup minute belongs to the day containing its start,
		// even if the last event is just past the window-relative day boundary.
		rows := make([]RequestLogRow, 0, 3)
		for _, at := range []time.Time{next.Add(-ms), next.Add(ms), next.Add(30 * time.Second)} {
			rows = append(rows, RequestLogRow{TSUnixMs: at.UnixMilli(), Namespace: ns, StatusCode: 200})
		}
		if err := s.InsertBatch(ctx, rows); err != nil {
			t.Fatal(err)
		}
		got, err := s.QueryOverview(ctx, OverviewQuery{Namespace: ns, From: from, To: next.Add(time.Hour)})
		want := []TimeseriesPoint{{TS: from.UnixMilli(), Requests: 2}, {TS: next.UnixMilli(), Requests: 1}}
		if err != nil || got.Summary.TotalRequests != 3 || !reflect.DeepEqual(got.Timeseries, want) {
			t.Fatalf("series=%+v err=%v", got.Timeseries, err)
		}
	})
	t.Run("cappedSubject", func(t *testing.T) {
		ns := rand.Text()
		from := start.Add(30 * time.Second)
		rows := make([]RequestLogRow, 0, maxRollupSubjectsPerBucket+1)
		for i := range maxRollupSubjectsPerBucket {
			rows = append(rows, RequestLogRow{TSUnixMs: start.UnixMilli(), Namespace: ns, Subject: strconv.Itoa(i), StatusCode: 200})
		}
		rows = append(rows, RequestLogRow{TSUnixMs: from.UnixMilli(), Namespace: ns, Subject: "overflow", StatusCode: 200})
		if err := s.InsertBatch(ctx, rows); err != nil {
			t.Fatal(err)
		}
		got, err := s.QueryOverview(ctx, OverviewQuery{Namespace: ns, From: from, To: from.Add(25 * time.Hour)})
		if err != nil || got.Summary.TotalRequests != 1 || !reflect.DeepEqual(got.TopSubjects, []OverviewTopEntry{{Key: "_other", Requests: 1}}) {
			t.Fatalf("subjects=%+v err=%v", got.TopSubjects, err)
		}
	})
	t.Run("expiredDetails", func(t *testing.T) {
		ns := rand.Text()
		from := start.Add(30 * time.Second)
		to := from.Add(25 * time.Hour)
		q := OverviewQuery{From: from, To: to, Namespace: ns, ReleaseGroup: "g"}
		rows := make([]RequestLogRow, 0, 5)
		for _, at := range []time.Time{from.Add(-ms), from, from.Add(time.Hour), to, to.Add(ms)} {
			rows = append(rows, RequestLogRow{TSUnixMs: at.UnixMilli(), Namespace: ns, ReleaseGroup: "g", StatusCode: 200, DurationMs: 15})
		}
		if err := s.InsertBatch(ctx, rows); err != nil {
			t.Fatal(err)
		}
		// Model retention without pruning unrelated rows in an opt-in test database.
		for _, tc := range []struct {
			through time.Time
			want    int64
		}{{to.Add(-ms), 2}, {to.Add(ms), 1}} {
			if _, err := db.ExecContext(ctx, prepare("DELETE FROM "+detailTable+" WHERE namespace = ? AND ts_unix_ms <= ?", bind), ns, tc.through.UnixMilli()); err != nil {
				t.Fatal(err)
			}
			got, err := s.QueryOverview(ctx, q)
			if err != nil {
				t.Fatal(err)
			}
			// Exact refers only to short-window latency percentiles. A long
			// window has no evidence of completeness after boundary pruning.
			wire, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(wire, &fields); err != nil {
				t.Fatal(err)
			}
			if fields["latency"] != nil || fields["exact"] != nil || fields["coverage"] != nil {
				t.Fatalf("unexpected precision or coverage claim: %s", wire)
			}
			if got.Summary.TotalRequests != tc.want || int64(len(got.Timeseries)) != tc.want || len(got.TopSubjects) != 1 || got.TopSubjects[0].Key != "_anonymous" || got.TopSubjects[0].Requests != tc.want {
				t.Fatalf("through=%v got=%+v", tc.through, got)
			}
		}
		// Fully covered boundary minutes remain available from rollups alone.
		q.From, q.To = start, to.Truncate(time.Minute).Add(time.Minute-ms)
		got, err := s.QueryOverview(ctx, q)
		if err != nil || got.Summary.TotalRequests != 5 {
			t.Fatalf("complete minutes=%+v err=%v", got, err)
		}
	})
}
