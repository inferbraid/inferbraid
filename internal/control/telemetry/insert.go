package telemetry

import (
	"context"
	"database/sql"
)

const insertRequestLogSQL = `
INSERT INTO ` + detailTable + ` (
    ts_unix_ms, request_id, release_group, instance_id, namespace, entry_id, route_key,
    operation_id, pool_id, endpoint_id, subject, listener, status_code, result, failure_kind,
    attempts, attempt_failures, stream, duration_ms, ttft_ms, usage_availability, usage_semantics,
    input_tokens, output_tokens, total_tokens
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// insertBatch writes redacted rows and their minute rollup in one transaction.
func insertBatch(ctx context.Context, db *sql.DB, bind rebind, rows []RequestLogRow) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, prepare(insertRequestLogSQL, bind))
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()
	for _, row := range rows {
		stream := 0
		if row.Stream {
			stream = 1
		}
		if _, err := stmt.ExecContext(ctx,
			row.TSUnixMs, row.RequestID, row.ReleaseGroup, row.InstanceID, row.Namespace, row.EntryID,
			row.RouteKey, row.OperationID, row.PoolID, row.EndpointID, row.Subject, row.Listener,
			row.StatusCode, row.Result, row.FailureKind, row.Attempts, row.AttemptFailures, stream,
			row.DurationMs, row.TTFTMs, row.UsageAvailability, row.UsageSemantics,
			nullableInt64(row.InputTokens), nullableInt64(row.OutputTokens), nullableInt64(row.TotalTokens),
		); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := upsertRollup(ctx, tx, row, bind); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}
