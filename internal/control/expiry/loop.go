// Package expiry drives periodic control-plane deadline scans.
package expiry

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/store"
)

// Allow a slow Store to take longer than the polling interval, but bound each
// attempt independently so a stalled scan cannot consume the loop indefinitely.
const scanTimeout = 30 * time.Second

// Run scans serially until cancellation. Wait a full interval after each
// attempt, even if the previous scan failed or took longer than the interval.
func Run(ctx context.Context, name string, interval time.Duration, scan func(context.Context, time.Time) error) error {
	if interval <= 0 {
		interval = time.Second
	}
	timer := time.NewTimer(interval)
	defer timer.Stop()
	failures := 0
	var lastWarning time.Time
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		attempt, cancel := context.WithTimeout(ctx, scanTimeout)
		err := scan(attempt, time.Now().UTC())
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			failures++
			if failures == 1 || time.Since(lastWarning) >= time.Minute {
				// Store errors can contain connection details or object payloads.
				slog.WarnContext(ctx, "expiry scan failed, will retry", "scan", name, "reason", reason(err), "failures", failures)
				lastWarning = time.Now()
			}
		} else if failures != 0 {
			slog.InfoContext(ctx, "expiry scan recovered", "scan", name, "failures", failures)
			failures = 0
		}
		timer.Reset(interval)
	}
}

func reason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, store.ErrConflict):
		return "conflict"
	case errors.Is(err, store.ErrNotSupported):
		return "unsupported"
	default:
		return "store_error"
	}
}
