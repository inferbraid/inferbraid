package expiry

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestRunBoundsAttemptsAndReportsRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		previous := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		defer slog.SetDefault(previous)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls int
		scan := func(attempt context.Context, now time.Time) error {
			calls++
			if deadline, ok := attempt.Deadline(); !ok || deadline.Sub(now) != scanTimeout {
				t.Errorf("unexpected scan deadline: %v at %v", deadline, now)
			}
			switch calls {
			case 1, 65:
				<-attempt.Done()
				return attempt.Err()
			case 64:
				return nil
			default:
				return errors.New("private store details")
			}
		}
		done := make(chan error, 1)
		go func() { done <- Run(ctx, "test", 0, scan) }()
		// The first attempt times out. Each following attempt, including
		// retries, waits a full second. Cancel during the last blocked scan.
		time.Sleep(scanTimeout + 65*time.Second + time.Millisecond)
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || calls != 65 {
			t.Fatalf("calls=%d exit=%v", calls, err)
		}
		out := logs.String()
		if strings.Count(out, "expiry scan failed") != 2 || !strings.Contains(out, "reason=timeout") ||
			strings.Count(out, "expiry scan recovered") != 1 || !strings.Contains(out, "failures=63") ||
			strings.Contains(out, "private store details") {
			t.Fatalf("unexpected expiry logs: %s", out)
		}
	})
}
