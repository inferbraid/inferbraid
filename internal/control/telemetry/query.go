package telemetry

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	detailTable           = "telemetry_request_logs"
	rollupTable           = "telemetry_rollup_minute"
	minuteMs              = int64(60_000)
	dayMs                 = 24 * 60 * minuteMs
	overviewExactWindow   = 24 * time.Hour
	overviewLatencySample = 10_000
	overviewTopLimit      = 10
)

// queryDB is the read boundary shared by the SQLite and PostgreSQL adapters.
type queryDB interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// rebind is nil for SQLite (question marks) and set for PostgreSQL ($n).
type rebind func(string) string

func prepare(query string, bind rebind) string {
	if bind == nil {
		return query
	}
	return bind(query)
}

func postgresPlaceholders(query string) string {
	var out strings.Builder
	index := 0
	for _, char := range query {
		if char == '?' {
			index++
			out.WriteString("$" + strconv.Itoa(index))
			continue
		}
		out.WriteRune(char)
	}
	return out.String()
}

// windowFilter appends the shared time, namespace, and release group scope.
// Every dashboard read must apply release_group in SQL, not only in RBAC.
func windowFilter(column string, from, to time.Time, namespace, releaseGroup string) (query string, args []any) {
	args = make([]any, 0, 4)
	if !from.IsZero() {
		query += " AND " + column + " >= ?"
		args = append(args, from.UTC().UnixMilli())
	}
	if !to.IsZero() {
		query += " AND " + column + " <= ?"
		args = append(args, to.UTC().UnixMilli())
	}
	if namespace != "" {
		query += " AND namespace = ?"
		args = append(args, namespace)
	}
	if releaseGroup != "" {
		query += " AND release_group = ?"
		args = append(args, releaseGroup)
	}
	return query, args
}

func overviewShape(query OverviewQuery) (exact bool, bucketMs int64) {
	span := query.To.Sub(query.From)
	if query.From.IsZero() || query.To.IsZero() || span <= 0 {
		span = overviewExactWindow
	}
	if span > overviewExactWindow {
		return true, dayMs
	}
	if span <= time.Hour {
		return false, minuteMs
	}
	return false, 15 * minuteMs
}

func queryOverview(ctx context.Context, db queryDB, bind rebind, query OverviewQuery) (OverviewResult, error) {
	useRollup, bucketMs := overviewShape(query)
	summary, err := querySummary(ctx, db, bind, query, useRollup)
	if err != nil {
		return OverviewResult{}, err
	}
	result := OverviewResult{
		Summary:     summary,
		Timeseries:  []TimeseriesPoint{},
		TopModels:   []OverviewTopEntry{},
		TopSubjects: []OverviewTopEntry{},
		TopPools:    []OverviewTopEntry{},
	}
	if !useRollup {
		latency, err := queryLatency(ctx, db, bind, query)
		if err != nil {
			return OverviewResult{}, err
		}
		result.Latency = latency
	}
	result.Timeseries, err = queryTimeseries(ctx, db, bind, query, useRollup, bucketMs)
	if err != nil {
		return OverviewResult{}, err
	}
	for _, ranking := range []struct {
		column string
		target *[]OverviewTopEntry
	}{
		{"route_key", &result.TopModels},
		{"subject", &result.TopSubjects},
		{"pool_id", &result.TopPools},
	} {
		*ranking.target, err = queryTop(ctx, db, bind, query, useRollup, ranking.column)
		if err != nil {
			return OverviewResult{}, err
		}
	}
	return result, nil
}

func querySummary(ctx context.Context, db queryDB, bind rebind, query OverviewQuery, useRollup bool) (OverviewSummary, error) {
	var sqlText string
	if useRollup {
		sqlText = `
SELECT COALESCE(SUM(requests_total), 0), COALESCE(SUM(requests_success), 0),
  COALESCE(SUM(requests_4xx), 0), COALESCE(SUM(requests_5xx), 0),
  COALESCE(SUM(input_tokens_sum), 0), COALESCE(SUM(output_tokens_sum), 0),
  COALESCE(SUM(total_tokens_sum), 0), COALESCE(SUM(reported_usage_count), 0),
  COALESCE(SUM(missing_usage_count), 0),
  CASE WHEN COALESCE(SUM(requests_total), 0) > 0 THEN SUM(duration_ms_sum) / SUM(requests_total) ELSE 0 END,
  CASE WHEN COALESCE(SUM(ttft_count), 0) > 0 THEN SUM(ttft_ms_sum) / SUM(ttft_count) ELSE 0 END
FROM ` + rollupTable + ` WHERE 1=1`
	} else {
		sqlText = `
SELECT COUNT(*) AS total,
  COALESCE(SUM(CASE WHEN status_code BETWEEN 200 AND 299 AND failure_kind = '' AND result IN ('', 'completed') THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN status_code BETWEEN 400 AND 499 THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN status_code >= 500 THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0), COALESCE(SUM(total_tokens), 0),
  COALESCE(SUM(CASE WHEN usage_availability = 'reported' THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN usage_availability = 'missing' THEN 1 ELSE 0 END), 0),
  CAST(COALESCE(AVG(duration_ms), 0) AS INTEGER), CAST(COALESCE(AVG(NULLIF(ttft_ms, 0)), 0) AS INTEGER)
FROM ` + detailTable + ` WHERE 1=1`
	}
	timeColumn := "ts_unix_ms"
	if useRollup {
		timeColumn = "bucket_unix_ms"
	}
	scope, args := windowFilter(timeColumn, query.From, query.To, query.Namespace, query.ReleaseGroup)
	var summary OverviewSummary
	err := db.QueryRowContext(ctx, prepare(sqlText+scope, bind), args...).Scan(
		&summary.TotalRequests, &summary.SuccessRequests, &summary.Error4xx, &summary.Error5xx,
		&summary.InputTokens, &summary.OutputTokens, &summary.TotalTokens,
		&summary.ReportedUsageCount, &summary.MissingUsageCount,
		&summary.AvgLatencyMs, &summary.AvgTtftMs,
	)
	if err != nil {
		return OverviewSummary{}, err
	}
	return summary, nil
}

func queryLatency(ctx context.Context, db queryDB, bind rebind, query OverviewQuery) (*OverviewLatency, error) {
	scope, args := windowFilter("ts_unix_ms", query.From, query.To, query.Namespace, query.ReleaseGroup)
	rows, err := db.QueryContext(ctx, prepare(`
SELECT duration_ms, ttft_ms FROM `+detailTable+` WHERE 1=1`+scope+`
ORDER BY id DESC LIMIT `+strconv.Itoa(overviewLatencySample), bind), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	latencies := make([]int64, 0, 256)
	ttfts := make([]int64, 0, 256)
	for rows.Next() {
		var duration, ttft int64
		if err := rows.Scan(&duration, &ttft); err != nil {
			return nil, err
		}
		latencies = append(latencies, duration)
		if ttft > 0 {
			ttfts = append(ttfts, ttft)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &OverviewLatency{
		SampleSize:   int64(len(latencies)),
		P50LatencyMs: percentile(latencies, 0.50),
		P95LatencyMs: percentile(latencies, 0.95),
		P50TtftMs:    percentile(ttfts, 0.50),
		P95TtftMs:    percentile(ttfts, 0.95),
		Exact:        true,
	}, nil
}

// percentile uses the nearest-rank method over a sorted copy.
func percentile(values []int64, fraction float64) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]int64(nil), values...)
	slices.Sort(sorted)
	rank := int(fraction*float64(len(sorted)) + 0.999999999)
	rank = max(rank, 1)
	rank = min(rank, len(sorted))
	return sorted[rank-1]
}

func queryTimeseries(
	ctx context.Context, db queryDB, bind rebind, query OverviewQuery, useRollup bool, bucketMs int64,
) ([]TimeseriesPoint, error) {
	bucket := strconv.FormatInt(bucketMs, 10)
	// Anchor buckets to the requested window so a short window does not split
	// across wall-clock boundaries. Scope guarantees ts >= From, so the offset
	// is non-negative and integer division is safe on both SQLite and PostgreSQL.
	origin := int64(0)
	if !query.From.IsZero() {
		origin = query.From.UTC().UnixMilli()
	}
	originText := strconv.FormatInt(origin, 10)
	detailBucket := "((ts_unix_ms - " + originText + ") / " + bucket + ") * " + bucket + " + " + originText
	rollupBucket := "((bucket_unix_ms - " + originText + ") / " + bucket + ") * " + bucket + " + " + originText
	scope, args := windowFilter("ts_unix_ms", query.From, query.To, query.Namespace, query.ReleaseGroup)
	sqlText := `
SELECT ` + detailBucket + ` AS bucket,
  COUNT(*), SUM(CASE WHEN status_code >= 400 OR failure_kind <> '' OR result NOT IN ('', 'completed') THEN 1 ELSE 0 END),
  COALESCE(SUM(input_tokens), 0), COALESCE(SUM(output_tokens), 0),
  CAST(COALESCE(AVG(duration_ms), 0) AS INTEGER), CAST(COALESCE(AVG(NULLIF(ttft_ms, 0)), 0) AS INTEGER)
FROM ` + detailTable + ` WHERE 1=1` + scope + ` GROUP BY bucket ORDER BY bucket`
	if useRollup {
		scope, args = windowFilter("bucket_unix_ms", query.From, query.To, query.Namespace, query.ReleaseGroup)
		sqlText = `
SELECT ` + rollupBucket + ` AS bucket,
  SUM(requests_total), SUM(requests_total) - SUM(requests_success),
  SUM(input_tokens_sum), SUM(output_tokens_sum),
  CASE WHEN SUM(requests_total) > 0 THEN SUM(duration_ms_sum) / SUM(requests_total) ELSE 0 END,
  CASE WHEN SUM(ttft_count) > 0 THEN SUM(ttft_ms_sum) / SUM(ttft_count) ELSE 0 END
FROM ` + rollupTable + ` WHERE 1=1` + scope + ` GROUP BY bucket ORDER BY bucket`
	}
	rows, err := db.QueryContext(ctx, prepare(sqlText, bind), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := make([]TimeseriesPoint, 0)
	for rows.Next() {
		var point TimeseriesPoint
		if err := rows.Scan(
			&point.TS, &point.Requests, &point.Errors, &point.InputTokens,
			&point.OutputTokens, &point.AvgLatencyMs, &point.AvgTtftMs,
		); err != nil {
			return nil, err
		}
		points = append(points, point)
	}
	return points, rows.Err()
}

func queryTop(
	ctx context.Context, db queryDB, bind rebind, query OverviewQuery, useRollup bool, column string,
) ([]OverviewTopEntry, error) {
	switch column {
	case "route_key", "subject", "pool_id":
	default:
		return nil, fmt.Errorf("telemetry: unsupported ranking column %q", column)
	}
	scope, args := windowFilter("ts_unix_ms", query.From, query.To, query.Namespace, query.ReleaseGroup)
	sqlText := `
SELECT ` + column + `, COUNT(*), SUM(CASE WHEN status_code >= 400 OR failure_kind <> '' OR result NOT IN ('', 'completed') THEN 1 ELSE 0 END),
  COALESCE(SUM(total_tokens), 0), CAST(COALESCE(AVG(duration_ms), 0) AS INTEGER)
FROM ` + detailTable + ` WHERE 1=1` + scope + `
GROUP BY ` + column + ` ORDER BY COUNT(*) DESC LIMIT ` + strconv.Itoa(overviewTopLimit)
	if useRollup {
		scope, args = windowFilter("bucket_unix_ms", query.From, query.To, query.Namespace, query.ReleaseGroup)
		sqlText = `
SELECT ` + column + `, SUM(requests_total), SUM(requests_total) - SUM(requests_success),
  SUM(total_tokens_sum),
  CASE WHEN SUM(requests_total) > 0 THEN SUM(duration_ms_sum) / SUM(requests_total) ELSE 0 END
FROM ` + rollupTable + ` WHERE 1=1` + scope + `
GROUP BY ` + column + ` ORDER BY SUM(requests_total) DESC LIMIT ` + strconv.Itoa(overviewTopLimit)
	}
	rows, err := db.QueryContext(ctx, prepare(sqlText, bind), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]OverviewTopEntry, 0, overviewTopLimit)
	for rows.Next() {
		var item OverviewTopEntry
		if err := rows.Scan(&item.Key, &item.Requests, &item.Errors, &item.TotalTokens, &item.AvgLatencyMs); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func queryLogs(ctx context.Context, db queryDB, bind rebind, filter LogFilter) (LogPage, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	var sqlText strings.Builder
	sqlText.WriteString(`
SELECT id, ts_unix_ms, request_id, release_group, instance_id, namespace, entry_id, route_key,
       operation_id, pool_id, endpoint_id, subject, listener, status_code, result, failure_kind,
       attempts, attempt_failures, stream, duration_ms, ttft_ms, usage_availability, usage_semantics,
       input_tokens, output_tokens, total_tokens
FROM ` + detailTable + ` WHERE 1=1`)
	args := make([]any, 0, 16)
	if filter.Cursor > 0 {
		sqlText.WriteString(" AND id < ?")
		args = append(args, filter.Cursor)
	}
	scope, scopeArgs := windowFilter("ts_unix_ms", filter.From, filter.To, filter.Namespace, filter.ReleaseGroup)
	sqlText.WriteString(scope)
	args = append(args, scopeArgs...)
	for _, match := range []struct {
		column, value string
	}{
		{"route_key", filter.RouteKey}, {"pool_id", filter.PoolID}, {"subject", filter.Subject},
		{"operation_id", filter.OperationID}, {"request_id", filter.RequestID},
	} {
		if match.value != "" {
			sqlText.WriteString(" AND ")
			sqlText.WriteString(match.column)
			sqlText.WriteString(" = ?")
			args = append(args, match.value)
		}
	}
	switch filter.StatusClass {
	case "2xx":
		sqlText.WriteString(" AND status_code BETWEEN 200 AND 299")
	case "4xx":
		sqlText.WriteString(" AND status_code BETWEEN 400 AND 499")
	case "5xx":
		sqlText.WriteString(" AND status_code >= 500")
	}
	sqlText.WriteString(" ORDER BY id DESC LIMIT ?")
	args = append(args, limit+1)
	rows, err := db.QueryContext(ctx, prepare(sqlText.String(), bind), args...)
	if err != nil {
		return LogPage{}, err
	}
	defer rows.Close()
	items := make([]RequestLogRow, 0, limit)
	var nextCursor int64
	for rows.Next() {
		// The extra match proves there is another page. The exclusive
		// cursor must still point to the last row returned to the caller.
		if len(items) == limit {
			nextCursor = items[len(items)-1].ID
			break
		}
		var id int64
		var stream int
		var input, output, total sql.NullInt64
		row := RequestLogRow{}
		if err := rows.Scan(
			&id, &row.TSUnixMs, &row.RequestID, &row.ReleaseGroup, &row.InstanceID, &row.Namespace,
			&row.EntryID, &row.RouteKey, &row.OperationID, &row.PoolID, &row.EndpointID, &row.Subject,
			&row.Listener, &row.StatusCode, &row.Result, &row.FailureKind, &row.Attempts, &row.AttemptFailures,
			&stream, &row.DurationMs, &row.TTFTMs, &row.UsageAvailability, &row.UsageSemantics,
			&input, &output, &total,
		); err != nil {
			return LogPage{}, err
		}
		row.Stream = stream == 1
		row.InputTokens = nullInt64(input)
		row.OutputTokens = nullInt64(output)
		row.TotalTokens = nullInt64(total)
		row.ID = id
		row.AttemptsSummary = attemptsSummary(row)
		items = append(items, row)
	}
	return LogPage{Items: items, NextCursor: nextCursor}, rows.Err()
}

// attemptsSummary derives the bounded failure count and host classifications
// from the compact failure JSON, never from raw errors or URLs.
func attemptsSummary(row RequestLogRow) AttemptsSummary {
	summary := AttemptsSummary{}
	var entries []struct {
		PoolID      string `json:"poolId"`
		FailureKind string `json:"failureKind"`
	}
	if row.AttemptFailures != "" {
		if err := json.Unmarshal([]byte(row.AttemptFailures), &entries); err == nil {
			summary.FailureCount = len(entries)
			seen := make(map[string]bool, len(entries))
			for _, entry := range entries {
				if entry.FailureKind == "" || seen[entry.FailureKind] {
					continue
				}
				seen[entry.FailureKind] = true
				summary.FailureKinds = append(summary.FailureKinds, entry.FailureKind)
			}
			sort.Strings(summary.FailureKinds)
		}
	}
	if summary.FailureCount == 0 && row.FailureKind != "" {
		summary.FailureCount = 1
		summary.FailureKinds = []string{row.FailureKind}
	}
	return summary
}

// ErrUnsupportedCallerKeyStatsWindow rejects windows outside the whitelist.
var ErrUnsupportedCallerKeyStatsWindow = errors.New("telemetry: unsupported caller key stats window")

// callerKeyStatsWindow maps the whitelist to a fixed duration.
func callerKeyStatsWindow(window string) (string, time.Duration, error) {
	switch strings.TrimSpace(window) {
	case "", "24h":
		return "24h", 24 * time.Hour, nil
	case "7d":
		return "7d", 7 * 24 * time.Hour, nil
	case "30d":
		return "30d", 30 * 24 * time.Hour, nil
	default:
		return "", 0, ErrUnsupportedCallerKeyStatsWindow
	}
}

func queryCallerKeyStats(
	ctx context.Context, db queryDB, bind rebind, query CallerKeyStatsQuery,
) (CallerKeyStatsResult, error) {
	window, span, err := callerKeyStatsWindow(query.Window)
	if err != nil {
		return CallerKeyStatsResult{}, err
	}
	now := query.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	to := now.UTC()
	from := to.Add(-span)
	scope, args := windowFilter("ts_unix_ms", from, to, query.Namespace, query.ReleaseGroup)
	rows, err := db.QueryContext(ctx, prepare(`
SELECT subject, COUNT(*), SUM(CASE WHEN status_code >= 400 OR failure_kind <> '' OR result NOT IN ('', 'completed') THEN 1 ELSE 0 END),
  COALESCE(SUM(total_tokens), 0), MAX(ts_unix_ms)
FROM `+detailTable+` WHERE 1=1`+scope+`
GROUP BY subject ORDER BY COUNT(*) DESC`, bind), args...)
	if err != nil {
		return CallerKeyStatsResult{}, err
	}
	defer rows.Close()
	result := CallerKeyStatsResult{Window: window, Items: []CallerKeyStat{}}
	for rows.Next() {
		var item CallerKeyStat
		var lastSeen sql.NullInt64
		if err := rows.Scan(&item.Subject, &item.Requests, &item.Errors, &item.TotalTokens, &lastSeen); err != nil {
			return CallerKeyStatsResult{}, err
		}
		if lastSeen.Valid {
			item.LastSeenAt = time.UnixMilli(lastSeen.Int64).UTC().Format(time.RFC3339)
		}
		result.Items = append(result.Items, item)
	}
	return result, rows.Err()
}
