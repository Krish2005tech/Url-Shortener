package clicks

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"shortener/internal/db"
	"shortener/internal/store"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newStore(t *testing.T) *store.Store {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store.New(d, nil)
}

func TestCloseFlushesQueuedClicks(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	l, _ := s.CreateLink(ctx, "abc", "https://example.com")
	r := New(s, 100, 1000, time.Hour, quiet) // nothing would be written before Close
	for i := 0; i < 5; i++ {
		r.Record(store.Click{LinkID: l.ID, At: time.Now(), ReferrerHost: "ref.example"})
	}
	if n, _ := s.CountClicks(ctx, l.ID); n != 0 {
		t.Fatalf("%d clicks written before Close", n)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountClicks(ctx, l.ID); n != 5 {
		t.Fatalf("%d clicks after Close, want 5", n)
	}
	r.Record(store.Click{LinkID: l.ID, At: time.Now()}) // after Close: dropped, no panic
	if st := r.Stats(); st.Written != 5 || st.Dropped != 1 {
		t.Fatalf("%+v", st)
	}
}

func TestBatchesAreWrittenByTimer(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	l, _ := s.CreateLink(ctx, "abc", "https://example.com")
	r := New(s, 100, 1000, 20*time.Millisecond, quiet)
	defer r.Close(ctx)
	r.Record(store.Click{LinkID: l.ID, At: time.Now()})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if n, _ := s.CountClicks(ctx, l.ID); n == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the click was not written by the timer")
}

func TestDeletedLinkWhileQueued(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	keep, _ := s.CreateLink(ctx, "keep", "https://example.com")
	gone, _ := s.CreateLink(ctx, "gone", "https://example.com")
	r := New(s, 100, 1000, time.Hour, quiet)
	r.Record(store.Click{LinkID: gone.ID, At: time.Now()})
	r.Record(store.Click{LinkID: keep.ID, At: time.Now()})
	s.DeleteLink(ctx, gone.ID)
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if st := r.Stats(); st.Written != 1 || st.Skipped != 1 || st.Dropped != 0 {
		t.Fatalf("%+v", st)
	}
	if n, _ := s.CountClicks(ctx, keep.ID); n != 1 {
		t.Fatalf("kept link has %d clicks", n)
	}
}

// blockingWriter holds the first batch until released, so the queue fills up.
type blockingWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	n       int
}

func (b *blockingWriter) InsertClicks(_ context.Context, c []store.Click) (int, error) {
	b.once.Do(func() { close(b.started) })
	<-b.release
	b.mu.Lock()
	b.n += len(c)
	b.mu.Unlock()
	return len(c), nil
}

func TestFullQueueDropsWithoutBlocking(t *testing.T) {
	w := &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	r := New(w, 3, 1, time.Hour, quiet)
	r.Record(store.Click{LinkID: 1}) // taken by the writer, which then blocks
	<-w.started
	start := time.Now()
	for i := 0; i < 10; i++ {
		r.Record(store.Click{LinkID: 1}) // 3 fit in the queue, 7 are dropped
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("Record blocked")
	}
	if st := r.Stats(); st.Dropped != 7 || st.Queued != 3 {
		t.Fatalf("%+v", st)
	}
	close(w.release)
	r.Close(context.Background())
	if w.n != 4 {
		t.Fatalf("wrote %d, want 4", w.n)
	}
}
