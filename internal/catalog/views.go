package catalog

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nexus/internal/store"
)

// viewRecorder batches product-view analytics.
//
// Requests call record() and return immediately: the event goes onto a
// buffered channel (a non-blocking send, so a full buffer drops the event
// instead of stalling the request) and a wake-up hint is signalled. A single
// background goroutine drains that channel on a ticker, when a batch has
// accumulated, or when asked explicitly, and writes one multi-row INSERT per
// batch.
//
// The channel is the *only* queue and drainLocked (under mu) is the *only*
// consumer. That matters: if a goroutine could take an event off the channel
// and buffer it privately, an explicit flush could miss it. Keeping every
// event inside the lock-protected structures makes FlushViews deterministic -
// when it returns, every event it saw has been written.
//
// Invariant: mu is held whenever pending is touched and serialises the write
// sequence, so the ticker goroutine and an explicit flush never interleave.
type viewRecorder struct {
	st     *store.Store
	ch     chan viewEvent
	wake   chan struct{}
	period time.Duration
	batch  int
	stop   chan struct{}
	wg     sync.WaitGroup

	mu      sync.Mutex
	pending []viewEvent

	closed   atomic.Bool
	accepted atomic.Int64
	dropped  atomic.Int64
	recorded atomic.Int64
	failed   atomic.Int64
}

type viewEvent struct {
	ProductID int64
	At        time.Time
}

func newViewRecorder(st *store.Store, buffer int, period time.Duration, batch int) *viewRecorder {
	if buffer < 1 {
		buffer = 1
	}
	if period <= 0 {
		period = time.Second
	}
	if batch < 1 {
		batch = 1
	}
	return &viewRecorder{
		st:     st,
		ch:     make(chan viewEvent, buffer),
		wake:   make(chan struct{}, 1),
		period: period,
		batch:  batch,
		stop:   make(chan struct{}),
	}
}

// start launches the drain loop.
func (r *viewRecorder) start() {
	r.wg.Add(1)
	go r.loop()
}

func (r *viewRecorder) loop() {
	defer r.wg.Done()
	ticker := time.NewTicker(r.period)
	defer ticker.Stop()
	for {
		select {
		case <-r.stop:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = r.flushAll(ctx)
			cancel()
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = r.flushAll(ctx)
			cancel()
		case <-r.wake:
			// Only write early once a full batch has piled up; otherwise let
			// the ticker handle it so low traffic does not mean one INSERT per
			// page view.
			r.mu.Lock()
			queued := len(r.pending) + len(r.ch)
			r.mu.Unlock()
			if queued >= r.batch {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = r.flushAll(ctx)
				cancel()
			}
		}
	}
}

// record queues one view. It never blocks and never fails the caller.
func (r *viewRecorder) record(productID int64) {
	if productID <= 0 || r.closed.Load() {
		return
	}
	select {
	case r.ch <- viewEvent{ProductID: productID, At: time.Now().UTC()}:
		r.accepted.Add(1)
	default:
		// Buffer full: analytics is best effort, so the event is dropped
		// rather than applied back-pressure to the storefront.
		r.dropped.Add(1)
		return
	}
	select {
	case r.wake <- struct{}{}:
	default: // a wake-up is already pending
	}
}

// drainLocked moves everything buffered onto the pending batch. Called with mu
// held; it is the only consumer of r.ch.
func (r *viewRecorder) drainLocked() {
	for {
		select {
		case ev := <-r.ch:
			r.pending = append(r.pending, ev)
		default:
			return
		}
	}
}

// writePendingLocked persists the batch in chunks of at most r.batch rows.
// A chunk that fails stays queued for the next flush, bounded by maxBacklog so
// a permanently broken database cannot grow the backlog forever.
func (r *viewRecorder) writePendingLocked(ctx context.Context) error {
	const maxBacklog = 32 // batches
	var firstErr error
	for len(r.pending) > 0 {
		n := len(r.pending)
		if n > r.batch {
			n = r.batch
		}
		if err := r.insert(ctx, r.pending[:n]); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			// Keep the chunk for a retry, but never grow without bound: drop
			// the oldest events instead.
			for len(r.pending) > r.batch*maxBacklog {
				r.pending = r.pending[1:]
				r.failed.Add(1)
			}
			return firstErr
		}
		r.pending = r.pending[n:]
	}
	r.pending = nil // release the backing array
	return nil
}

// flushAll drains the channel and writes everything pending. When it returns
// without an error, every event that was accepted before the call has been
// persisted.
func (r *viewRecorder) flushAll(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drainLocked()
	return r.writePendingLocked(ctx)
}

// insert writes one batch with a single multi-row INSERT. The store records a
// single view per call; the batching policy lives here because it belongs to
// the recorder.
func (r *viewRecorder) insert(ctx context.Context, batch []viewEvent) error {
	if len(batch) == 0 {
		return nil
	}
	values := make([]string, 0, len(batch))
	args := make([]any, 0, len(batch)*2)
	for _, ev := range batch {
		values = append(values, "(?, ?)")
		args = append(args, ev.ProductID, ev.At.UTC().Format(time.RFC3339Nano))
	}
	q := "INSERT INTO product_views (product_id, created_at) VALUES " + strings.Join(values, ", ")
	if _, err := r.st.DB().ExecContext(ctx, q, args...); err != nil {
		r.failed.Add(int64(len(batch)))
		return err
	}
	r.recorded.Add(int64(len(batch)))
	return nil
}

// close stops the loop and flushes what is left. It is idempotent.
func (r *viewRecorder) close() error {
	if r.closed.Swap(true) {
		r.wg.Wait()
		return nil
	}
	close(r.stop)
	r.wg.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Anything recorded between the loop's final flush and the closed flag is
	// picked up here.
	return r.flushAll(ctx)
}

func (r *viewRecorder) stats() ViewStats {
	r.mu.Lock()
	pending := len(r.pending) + len(r.ch)
	r.mu.Unlock()
	return ViewStats{
		Accepted: r.accepted.Load(),
		Dropped:  r.dropped.Load(),
		Recorded: r.recorded.Load(),
		Errors:   r.failed.Load(),
		Pending:  pending,
	}
}
