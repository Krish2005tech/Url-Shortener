// Package clicks records visits without slowing redirects: clicks go into a bounded in-memory
// queue and a background goroutine writes them in batches.
package clicks

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"shortener/internal/store"
)

// Writer stores a batch of clicks and returns how many were written. Clicks for links that no
// longer exist are expected to be skipped, not to fail the batch.
type Writer interface {
	InsertClicks(ctx context.Context, clicks []store.Click) (int, error)
}

// Stats are counters since start.
type Stats struct {
	Queued  int    `json:"queued"`  // waiting in memory right now
	Written uint64 `json:"written"` // stored
	Dropped uint64 `json:"dropped"` // lost because the queue was full or a write failed
	Skipped uint64 `json:"skipped"` // their link was deleted before they were written
}

// Recorder queues clicks and writes them in batches.
type Recorder struct {
	w        Writer
	log      *slog.Logger
	interval time.Duration
	batch    int

	mu     sync.RWMutex // guards closed and the close of ch
	closed bool
	ch     chan store.Click
	done   chan struct{}

	written, dropped, skipped atomic.Uint64
}

// New starts a Recorder. queueSize bounds memory; batch is how many clicks trigger an early write.
func New(w Writer, queueSize, batch int, interval time.Duration, log *slog.Logger) *Recorder {
	r := &Recorder{
		w:        w,
		log:      log,
		interval: interval,
		batch:    batch,
		ch:       make(chan store.Click, queueSize),
		done:     make(chan struct{}),
	}
	go r.run()
	return r
}

// Record queues a click. It never blocks: if the queue is full the click is dropped and counted.
func (r *Recorder) Record(c store.Click) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed {
		r.dropped.Add(1)
		return
	}
	select {
	case r.ch <- c:
	default:
		r.dropped.Add(1)
	}
}

// Stats returns the counters.
func (r *Recorder) Stats() Stats {
	return Stats{Queued: len(r.ch), Written: r.written.Load(), Dropped: r.dropped.Load(), Skipped: r.skipped.Load()}
}

// Close stops accepting clicks, writes everything still queued and waits until that is done or
// ctx ends.
func (r *Recorder) Close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.ch)
	}
	r.mu.Unlock()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Recorder) run() {
	defer close(r.done)
	t := time.NewTicker(r.interval)
	defer t.Stop()
	buf := make([]store.Click, 0, r.batch)
	for {
		select {
		case c, ok := <-r.ch:
			if !ok {
				r.flush(buf)
				return
			}
			buf = append(buf, c)
			if len(buf) >= r.batch {
				r.flush(buf)
				buf = buf[:0]
			}
		case <-t.C:
			if len(buf) > 0 {
				r.flush(buf)
				buf = buf[:0]
			}
		}
	}
}

func (r *Recorder) flush(buf []store.Click) {
	if len(buf) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	n, err := r.w.InsertClicks(ctx, buf)
	if err != nil {
		r.dropped.Add(uint64(len(buf)))
		r.log.Error("could not save clicks", "count", len(buf), "err", err)
		return
	}
	r.written.Add(uint64(n))
	if skipped := len(buf) - n; skipped > 0 {
		r.skipped.Add(uint64(skipped))
	}
}
