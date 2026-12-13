package obsutil

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/inferbraid/inferbraid/sdk/go/plugin"
)

// DefaultQueueSize is the default bounded observation queue depth.
const DefaultQueueSize = 256

// Sink consumes one redacted event asynchronously.
type Sink interface {
	Write(context.Context, plugin.Event) error
}

// BatchSink consumes a redacted batch asynchronously.
type BatchSink interface {
	WriteBatch(context.Context, []plugin.Event) error
}

// Queue is a non-blocking event queue. Congestion drops events and never
// fails the request path.
type Queue struct {
	accepted atomic.Int64
	dropped  atomic.Int64
	backlog  atomic.Int64

	mu            sync.Mutex
	closed        bool
	queue         chan plugin.Event
	sink          Sink
	batch         BatchSink
	batchMax      int
	flushInterval time.Duration
	maxEventBytes int
	maxStringLen  int
	workers       int
	ctx           context.Context
	cancel        context.CancelFunc
	wg            sync.WaitGroup
}

// QueueOptions configures an async observer queue.
type QueueOptions struct {
	QueueSize int
	BatchMax  int
	// FlushInterval bounds how long a partial batch may wait in the queue.
	FlushInterval time.Duration
	Workers       int
	// MaxEventBytes and MaxStringLen bound a single observation. Zero disables
	// the corresponding check for observers that pre-project their payload.
	MaxEventBytes int
	MaxStringLen  int
	Sink          Sink
	BatchSink     BatchSink
}

// StartQueue launches a worker. Exactly one of Sink or BatchSink should be set.
func StartQueue(opts QueueOptions) *Queue {
	size := opts.QueueSize
	if size <= 0 {
		size = DefaultQueueSize
	}
	batchMax := opts.BatchMax
	if batchMax <= 0 {
		batchMax = 32
	}
	workers := opts.Workers
	if workers <= 0 {
		workers = 1
	}
	if workers > 8 {
		workers = 8
	}
	ctx, cancel := context.WithCancel(context.Background())
	q := &Queue{
		queue:         make(chan plugin.Event, size),
		sink:          opts.Sink,
		batch:         opts.BatchSink,
		batchMax:      batchMax,
		flushInterval: opts.FlushInterval,
		maxEventBytes: opts.MaxEventBytes,
		maxStringLen:  opts.MaxStringLen,
		workers:       workers,
		ctx:           ctx,
		cancel:        cancel,
	}
	q.wg.Add(workers)
	for range workers {
		if opts.BatchSink != nil {
			go q.runBatch()
		} else {
			go q.run()
		}
	}
	return q
}

// Enqueue redacts and enqueues without waiting for the sink.
func (q *Queue) Enqueue(batch plugin.EventBatch) plugin.EventAck {
	ack := plugin.EventAck{}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		ack.Dropped = len(batch.Events)
		q.dropped.Add(int64(ack.Dropped))
		return ack
	}
	for _, event := range batch.Events {
		redacted := RedactEvent(event)
		if !q.withinBounds(redacted) {
			ack.Dropped++
			continue
		}
		select {
		case q.queue <- redacted:
			ack.Accepted++
			q.backlog.Add(1)
		default:
			ack.Dropped++
		}
	}
	q.accepted.Add(int64(ack.Accepted))
	q.dropped.Add(int64(ack.Dropped))
	return ack
}

// Close stops the worker and waits within ctx.
func (q *Queue) Close(ctx context.Context) error {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		q.cancel()
		close(q.queue)
	}
	q.mu.Unlock()

	done := make(chan struct{})
	go func() {
		q.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return plugin.WrapError(plugin.KindTimeout, "observer_close_timeout", "wait for observer worker", ctx.Err())
	}
}

// AcceptedCount returns accepted events.
func (q *Queue) AcceptedCount() int64 { return q.accepted.Load() }

// DroppedCount returns dropped events.
func (q *Queue) DroppedCount() int64 { return q.dropped.Load() }

// Backlog returns the approximate queued but not yet sunk count.
func (q *Queue) Backlog() int64 { return q.backlog.Load() }

func (q *Queue) withinBounds(event plugin.Event) bool {
	if q.maxStringLen > 0 && (len(event.ID) > q.maxStringLen ||
		len(event.RequestID) > q.maxStringLen || len(event.AttemptID) > q.maxStringLen ||
		len(event.Type) > q.maxStringLen) {
		return false
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		return false
	}
	return q.maxEventBytes <= 0 || len(encoded) <= q.maxEventBytes
}

func (q *Queue) run() {
	if q.batch != nil {
		q.runBatch()
		return
	}
	defer q.wg.Done()
	for event := range q.queue {
		_ = q.sink.Write(q.ctx, event)
		q.backlog.Add(-1)
	}
}

func (q *Queue) runBatch() {
	defer q.wg.Done()
	buf := make([]plugin.Event, 0, q.batchMax)
	flush := func() {
		if len(buf) == 0 {
			return
		}
		_ = q.batch.WriteBatch(q.ctx, buf)
		q.backlog.Add(-int64(len(buf)))
		buf = buf[:0]
	}
	var ticker *time.Ticker
	var ticks <-chan time.Time
	if q.flushInterval > 0 {
		ticker = time.NewTicker(q.flushInterval)
		ticks = ticker.C
		defer ticker.Stop()
	}
	for {
		select {
		case event, ok := <-q.queue:
			if !ok {
				flush()
				return
			}
			buf = append(buf, event)
			if len(buf) >= q.batchMax {
				flush()
			}
		case <-ticks:
			flush()
		}
	}
}
