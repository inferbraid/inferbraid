package attempt_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/inferbraid/inferbraid/internal/dataplane/attempt"
)

func TestQueueBoundsActiveAndWaitingRequests(t *testing.T) {
	queue := attempt.NewQueue("entry-a", 1, 1, 250*time.Millisecond)
	releaseActive, err := queue.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	acquired := make(chan func(), 1)
	go func() {
		release, acquireErr := queue.Acquire(context.Background())
		if acquireErr == nil {
			acquired <- release
		}
	}()
	deadline := time.Now().Add(time.Second)
	for queue.Waiting() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if queue.Waiting() != 1 {
		t.Fatal("request did not enter bounded waiting queue")
	}

	_, err = queue.Acquire(context.Background())
	var full *attempt.QueueFullError
	if !errors.As(err, &full) || full.Scope != "entry-a" ||
		full.RetryAfter != 250*time.Millisecond {
		t.Fatalf("queue full error = %#v", err)
	}

	releaseActive()
	select {
	case releaseWaiting := <-acquired:
		releaseWaiting()
	case <-time.After(time.Second):
		t.Fatal("waiting request was not admitted")
	}
	if queue.Active() != 0 || queue.Waiting() != 0 {
		t.Fatalf("queue leaked counters: active=%d waiting=%d", queue.Active(), queue.Waiting())
	}
}

func TestQueueCancellationDoesNotLeakWaiter(t *testing.T) {
	queue := attempt.NewQueue("subject-a", 1, 1, 0)
	release, err := queue.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, acquireErr := queue.Acquire(ctx)
		done <- acquireErr
	}()
	deadline := time.Now().Add(time.Second)
	for queue.Waiting() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled acquire = %v", err)
	}
	release()
	if queue.Active() != 0 || queue.Waiting() != 0 {
		t.Fatalf("queue leaked counters: active=%d waiting=%d", queue.Active(), queue.Waiting())
	}
}

func TestQueueDoesNotAdmitAlreadyCanceledRequest(t *testing.T) {
	queue := attempt.NewQueue("entry-a", 1, 1, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := queue.Acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("already canceled acquire = %v", err)
	}
	if queue.Active() != 0 {
		t.Fatalf("canceled request consumed an active slot: %d", queue.Active())
	}
}
