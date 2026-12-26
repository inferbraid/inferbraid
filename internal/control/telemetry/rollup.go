package telemetry

import (
	"context"
	"database/sql"
	"errors"
)

const maxRollupSubjectsPerBucket = 500

func minuteBucket(tsUnixMs int64) int64 {
	const minuteMs = 60_000
	return (tsUnixMs / minuteMs) * minuteMs
}

func rollupSubject(
	ctx context.Context,
	tx *sql.Tx,
	bind rebind,
	bucket int64,
	namespace, releaseGroup, routeKey, poolID, subject string,
) (string, error) {
	if subject == "_other" {
		return subject, nil
	}
	if subject == "" {
		subject = "_anonymous"
	}
	var found int
	err := tx.QueryRowContext(ctx, prepare(`
SELECT 1 FROM `+rollupTable+`
WHERE bucket_unix_ms = ? AND namespace = ? AND release_group = ? AND route_key = ? AND pool_id = ? AND subject = ?
LIMIT 1`, bind),
		bucket, namespace, releaseGroup, routeKey, poolID, subject,
	).Scan(&found)
	if err == nil {
		return subject, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var distinct int
	if err := tx.QueryRowContext(ctx, prepare(`
SELECT COUNT(DISTINCT subject) FROM `+rollupTable+`
WHERE bucket_unix_ms = ? AND namespace = ? AND release_group = ? AND route_key = ? AND pool_id = ?
  AND subject != '_other'`, bind),
		bucket, namespace, releaseGroup, routeKey, poolID,
	).Scan(&distinct); err != nil {
		return "", err
	}
	if distinct >= maxRollupSubjectsPerBucket {
		return "_other", nil
	}
	return subject, nil
}

func upsertRollup(ctx context.Context, tx *sql.Tx, row RequestLogRow, bind rebind) error {
	bucket := minuteBucket(row.TSUnixMs)
	subject, err := rollupSubject(ctx, tx, bind, bucket, row.Namespace, row.ReleaseGroup, row.RouteKey, row.PoolID, row.Subject)
	if err != nil {
		return err
	}
	success := int64(0)
	err4 := int64(0)
	err5 := int64(0)
	switch {
	case row.StatusCode >= 200 && row.StatusCode < 300:
		// An interrupted response retains the committed status. It is
		// neither a success nor an HTTP 4xx/5xx response.
		if row.FailureKind == "" && (row.Result == "" || row.Result == "completed") {
			success = 1
		}
	case row.StatusCode >= 400 && row.StatusCode < 500:
		err4 = 1
	case row.StatusCode >= 500:
		err5 = 1
	case row.Result == "completed":
		success = 1
	default:
		err5 = 1
	}
	input := int64(0)
	output := int64(0)
	total := int64(0)
	if row.InputTokens != nil {
		input = *row.InputTokens
	}
	if row.OutputTokens != nil {
		output = *row.OutputTokens
	}
	if row.TotalTokens != nil {
		total = *row.TotalTokens
	}
	reported := int64(0)
	missing := int64(0)
	if row.UsageAvailability == "reported" {
		reported = 1
	}
	if row.UsageAvailability == "missing" {
		missing = 1
	}
	ttftCount := int64(0)
	ttftSum := row.TTFTMs
	if row.TTFTMs > 0 {
		ttftCount = 1
	}
	_, err = tx.ExecContext(ctx, prepare(`
INSERT INTO `+rollupTable+` AS existing (
    bucket_unix_ms, namespace, release_group, route_key, pool_id, subject,
    requests_total, requests_success, requests_4xx, requests_5xx,
    input_tokens_sum, output_tokens_sum, total_tokens_sum,
    reported_usage_count, missing_usage_count,
    duration_ms_sum, ttft_ms_sum, ttft_count
) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(bucket_unix_ms, namespace, release_group, route_key, pool_id, subject) DO UPDATE SET
    requests_total = existing.requests_total + 1,
    requests_success = existing.requests_success + excluded.requests_success,
    requests_4xx = existing.requests_4xx + excluded.requests_4xx,
    requests_5xx = existing.requests_5xx + excluded.requests_5xx,
    input_tokens_sum = existing.input_tokens_sum + excluded.input_tokens_sum,
    output_tokens_sum = existing.output_tokens_sum + excluded.output_tokens_sum,
    total_tokens_sum = existing.total_tokens_sum + excluded.total_tokens_sum,
    reported_usage_count = existing.reported_usage_count + excluded.reported_usage_count,
    missing_usage_count = existing.missing_usage_count + excluded.missing_usage_count,
    duration_ms_sum = existing.duration_ms_sum + excluded.duration_ms_sum,
    ttft_ms_sum = existing.ttft_ms_sum + excluded.ttft_ms_sum,
    ttft_count = existing.ttft_count + excluded.ttft_count`, bind),
		bucket, row.Namespace, row.ReleaseGroup, row.RouteKey, row.PoolID, subject,
		success, err4, err5, input, output, total, reported, missing,
		row.DurationMs, ttftSum, ttftCount,
	)
	return err
}
