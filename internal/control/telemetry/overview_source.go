package telemetry

import (
	"strings"
	"time"
)

type overviewRows struct {
	from   string
	args   []any
	rollup bool
}

func selectOverviewRows(q OverviewQuery, useRollup bool) overviewRows {
	if !useRollup {
		scope, args := windowFilter("ts_unix_ms", q.From, q.To, q.Namespace, q.ReleaseGroup)
		return overviewRows{from: detailTable + " WHERE 1=1" + scope, args: args}
	}
	return rollupRows(q, false)
}

// Long windows are inclusive at millisecond precision, like QueryLogs.
// Count complete minutes from rollups even after log expiry. Partial minutes
// can only contribute retained events: substituting a full minute after a
// time or row-limit prune could report traffic outside the requested window.
func rollupRows(q OverviewQuery, rankSubjects bool) overviewRows {
	first, last := q.From.UnixMilli(), q.To.UnixMilli()
	start, end := minuteBucket(first), minuteBucket(last)
	var edges [][2]int64
	if start != first {
		start += minuteMs
		edges = append(edges, [2]int64{first, start - 1})
	}
	if last != end+minuteMs-1 {
		edges = append(edges, [2]int64{end, last})
		end -= minuteMs
	}
	scope, args := windowFilter("bucket_unix_ms", time.UnixMilli(start), time.UnixMilli(end), q.Namespace, q.ReleaseGroup)
	if len(edges) == 0 {
		return overviewRows{from: rollupTable + " WHERE 1=1" + scope, args: args, rollup: true}
	}
	parts := []string{`SELECT bucket_unix_ms, route_key, pool_id, subject,
 requests_total, requests_success, requests_4xx, requests_5xx,
 input_tokens_sum, output_tokens_sum, total_tokens_sum, reported_usage_count,
 missing_usage_count, duration_ms_sum, ttft_ms_sum, ttft_count
 FROM ` + rollupTable + " WHERE 1=1" + scope}
	// PostgreSQL may execute correlated subject lookups in every UNION
	// branch even when the outer aggregate never reads the subject.
	subject := "d.subject"
	if rankSubjects {
		subject = cappedSubjectSQL
	}
	detail := detailAsRollup(subject)
	for _, edge := range edges {
		if rankSubjects {
			// Each edge lies in one known minute. Bind it explicitly so even
			// hashed EXISTS plans can restrict both lookups to that minute.
			bucket := minuteBucket(edge[0])
			args = append(args, bucket, bucket)
		}
		filter, values := windowFilter("ts_unix_ms", time.UnixMilli(edge[0]), time.UnixMilli(edge[1]), q.Namespace, q.ReleaseGroup)
		parts = append(parts, detail+filter)
		args = append(args, values...)
	}
	return overviewRows{from: "(" + strings.Join(parts, " UNION ALL ") + ") AS overview_rows", args: args, rollup: true}
}

// Project each boundary event onto the additive fields of upsertRollup.
// Keep its timestamp for day buckets anchored at the exact requested start.
func detailAsRollup(subject string) string {
	return `SELECT ts_unix_ms, route_key, pool_id, ` + subject + `,
 1,
 CASE WHEN status_code BETWEEN 200 AND 299 THEN
   CASE WHEN failure_kind = '' AND result IN ('','completed') THEN 1 ELSE 0 END
   WHEN status_code < 400 AND result = 'completed' THEN 1 ELSE 0 END,
 CASE WHEN status_code BETWEEN 400 AND 499 THEN 1 ELSE 0 END,
 CASE WHEN status_code >= 500 OR ((status_code < 200 OR status_code BETWEEN 300 AND 399)
   AND result <> 'completed') THEN 1 ELSE 0 END,
 COALESCE(input_tokens,0), COALESCE(output_tokens,0), COALESCE(total_tokens,0),
 CASE WHEN usage_availability = 'reported' THEN 1 ELSE 0 END,
 CASE WHEN usage_availability = 'missing' THEN 1 ELSE 0 END,
 duration_ms, ttft_ms, CASE WHEN ttft_ms > 0 THEN 1 ELSE 0 END
FROM ` + detailTable + ` d WHERE 1=1`
}

// Resolve capped subjects using the original minute's dimension keys.
const cappedSubjectSQL = ` CASE WHEN EXISTS (
   SELECT 1 FROM ` + rollupTable + ` r
   WHERE r.bucket_unix_ms = ?
     AND r.namespace = d.namespace AND r.release_group = d.release_group
     AND r.route_key = d.route_key AND r.pool_id = d.pool_id
     AND r.subject = COALESCE(NULLIF(d.subject,''),'_anonymous')
 ) THEN COALESCE(NULLIF(d.subject,''),'_anonymous')
 WHEN EXISTS (
   SELECT 1 FROM ` + rollupTable + ` r
   WHERE r.bucket_unix_ms = ?
     AND r.namespace = d.namespace AND r.release_group = d.release_group
     AND r.route_key = d.route_key AND r.pool_id = d.pool_id AND r.subject = '_other'
 ) THEN '_other' ELSE COALESCE(NULLIF(d.subject,''),'_anonymous') END`
