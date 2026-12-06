package attempt

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrQueueFull means the configured waiting bound was reached.
var ErrQueueFull = errors.New("attempt: request queue full")

// QueueFullError carries the local isolation scope and Retry-After guidance.
type QueueFullError struct {
	Scope      string
	RetryAfter time.Duration
}

func (e *QueueFullError) Error() string {
	return fmt.Sprintf("%s: scope %q", ErrQueueFull, e.Scope)
}

func (e *QueueFullError) Unwrap() error { return ErrQueueFull }

// Queue is a process-local bounded admission queue. Its scope must not be
// represented as a shared/global hard quota.
type Queue struct {
	mu sync.Mutex

	scope      string
	maxWaiting int
	retryAfter time.Duration
	slots      chan struct{}
	active     int
	waiting    int
}

// NewQueue constructs a queue with explicit active and waiting bounds.
func NewQueue(scope string, maxActive, maxWaiting int, retryAfter time.Duration) *Queue {
	return &Queue{
		scope: scope, maxWaiting: max(maxWaiting, 0), retryAfter: max(retryAfter, 0),
		slots: make(chan struct{}, max(maxActive, 0)),
	}
}

// Acquire waits for an active slot only after reserving bounded queue space.
func (q *Queue) Acquire(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case q.slots <- struct{}{}:
		q.mu.Lock()
		q.active++
		q.mu.Unlock()
		return q.releaseFunc(), nil
	default:
	}

	q.mu.Lock()
	if q.waiting >= q.maxWaiting {
		q.mu.Unlock()
		return nil, &QueueFullError{Scope: q.scope, RetryAfter: q.retryAfter}
	}
	q.waiting++
	q.mu.Unlock()

	select {
	case q.slots <- struct{}{}:
		q.mu.Lock()
		q.waiting--
		q.active++
		q.mu.Unlock()
		return q.releaseFunc(), nil
	case <-ctx.Done():
		q.mu.Lock()
		q.waiting--
		q.mu.Unlock()
		return nil, ctx.Err()
	}
}

// Active returns the current admitted request count.
func (q *Queue) Active() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.active
}

// Waiting returns the current bounded waiter count.
func (q *Queue) Waiting() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.waiting
}

func (q *Queue) releaseFunc() func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			<-q.slots
			q.mu.Lock()
			q.active--
			q.mu.Unlock()
		})
	}
}
