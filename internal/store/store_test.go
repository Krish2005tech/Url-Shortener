package store

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"shortener/internal/db"
)

func openDB(t *testing.T, file string) *db.DB {
	t.Helper()
	d, err := db.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return d
}

func newStore(t *testing.T) (*Store, *db.DB) {
	d := openDB(t, filepath.Join(t.TempDir(), "test.db"))
	return New(d, nil), d
}

func TestMigrateIsIdempotent(t *testing.T) {
	_, d := newStore(t)
	again, err := d.Migrate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("applied %v a second time", again)
	}
}

func TestPragmasOnEveryConnection(t *testing.T) {
	_, d := newStore(t)
	ctx := context.Background()
	// Hold several reader connections at once, so each pragma is checked on separate connections.
	conns := []interface{ Close() error }{}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for i := 0; i < 3; i++ {
		c, err := d.R.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		var mode string
		var fk, busy int
		c.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode)
		c.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk)
		c.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&busy)
		if mode != "wal" || fk != 1 || busy != 5000 {
			t.Fatalf("reader %d: journal_mode=%s foreign_keys=%d busy_timeout=%d", i, mode, fk, busy)
		}
		if _, err := c.ExecContext(ctx, `INSERT INTO settings VALUES ('make_password_hash', 'x', 'y')`); err == nil {
			t.Fatal("a reader connection could write")
		}
	}
	var fk, busy int
	d.W.QueryRow(`PRAGMA foreign_keys`).Scan(&fk)
	d.W.QueryRow(`PRAGMA busy_timeout`).Scan(&busy)
	if fk != 1 || busy != 5000 {
		t.Fatalf("writer: foreign_keys=%d busy_timeout=%d", fk, busy)
	}
}

func TestDatabaseRefusesBadCodes(t *testing.T) {
	// The app checks codes first; these go straight to the database to prove it refuses them too.
	s, _ := newStore(t)
	ctx := context.Background()
	for _, code := range []string{"", "123456789", "a b", "a.b", "héllo", "make", "ADMIN", "Api", "assets", "HEALTHZ"} {
		if _, err := s.CreateLink(ctx, code, "https://example.com"); !errors.Is(err, ErrRejected) {
			t.Errorf("CreateLink(%q) = %v, want ErrRejected", code, err)
		}
	}
	for _, code := range []string{"a", "a-b_C9", "12345678"} {
		if _, err := s.CreateLink(ctx, code, "https://example.com"); err != nil {
			t.Errorf("CreateLink(%q) = %v", code, err)
		}
	}
}

func TestCodesAreCaseSensitive(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if _, err := s.CreateLink(ctx, "abc", "https://a.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateLink(ctx, "ABC", "https://b.example"); err != nil {
		t.Fatalf("ABC after abc: %v", err)
	}
	if _, err := s.CreateLink(ctx, "abc", "https://c.example"); !errors.Is(err, ErrCodeTaken) {
		t.Fatalf("abc twice: %v", err)
	}
	_, u, _ := s.Target(ctx, "abc")
	if u != "https://a.example" {
		t.Fatalf("abc now points to %s", u)
	}
}

// Two separate database handles (as if two processes) racing for one code: the UNIQUE
// constraint lets exactly one win.
func TestSameCodeFromTwoConnections(t *testing.T) {
	file := filepath.Join(t.TempDir(), "race.db")
	s1 := New(openDB(t, file), nil)
	s2 := New(openDB(t, file), nil)
	ctx := context.Background()
	for round := 0; round < 20; round++ {
		code := "r" + string(rune('a'+round))
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, 2)
		for i, s := range []*Store{s1, s2} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = s.CreateLink(ctx, code, "https://example.com/"+string(rune('0'+i)))
			}()
		}
		close(start)
		wg.Wait()
		ok, taken := 0, 0
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case errors.Is(err, ErrCodeTaken):
				taken++
			default:
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if ok != 1 || taken != 1 {
			t.Fatalf("round %d: %d succeeded, %d taken", round, ok, taken)
		}
	}
}

func TestDeleteCascadesAndFreesCode(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	l, _ := s.CreateLink(ctx, "gone", "https://example.com")
	if n, err := s.InsertClicks(ctx, []Click{{LinkID: l.ID, At: time.Now()}, {LinkID: l.ID, At: time.Now(), ReferrerHost: "x.example"}}); err != nil || n != 2 {
		t.Fatalf("InsertClicks = %d, %v", n, err)
	}
	if err := s.DeleteLink(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountClicks(ctx, l.ID); n != 0 {
		t.Fatalf("%d clicks left after delete", n)
	}
	if err := s.DeleteLink(ctx, l.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
	l2, err := s.CreateLink(ctx, "gone", "https://other.example")
	if err != nil {
		t.Fatalf("code not free after delete: %v", err)
	}
	if l2.ID == l.ID {
		t.Fatal("the deleted link's id was reused")
	}
}

func TestClicksForDeletedLinkAreSkipped(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	keep, _ := s.CreateLink(ctx, "keep", "https://example.com")
	gone, _ := s.CreateLink(ctx, "gone", "https://example.com")
	s.DeleteLink(ctx, gone.ID)
	n, err := s.InsertClicks(ctx, []Click{
		{LinkID: keep.ID, At: time.Now()},
		{LinkID: gone.ID, At: time.Now()},
		{LinkID: keep.ID, At: time.Now()},
	})
	if err != nil || n != 2 {
		t.Fatalf("InsertClicks = %d, %v; want 2, nil", n, err)
	}
	l, _ := s.LinkByID(ctx, keep.ID)
	if l.ClickCount != 2 {
		t.Fatalf("click_count = %d", l.ClickCount)
	}
}

func TestListLinks(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	d := openDB(t, filepath.Join(t.TempDir(), "list.db"))
	s := New(d, func() time.Time { return now })
	ctx := context.Background()
	for i, c := range []string{"bb", "aa", "cc", "d_d", "e-e"} {
		now = now.Add(time.Minute)
		u := "https://site" + string(rune('1'+i)) + ".example/"
		if c == "e-e" {
			u += "?off=50%25"
		}
		l, err := s.CreateLink(ctx, c, u)
		if err != nil {
			t.Fatal(err)
		}
		for k := 0; k < i; k++ {
			s.InsertClicks(ctx, []Click{{LinkID: l.ID, At: now}})
		}
	}
	codes := func(ls []Link) (out []string) {
		for _, l := range ls {
			out = append(out, l.Code)
		}
		return out
	}
	check := func(p ListParams, wantTotal int, want ...string) {
		t.Helper()
		ls, total, err := s.ListLinks(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		got := codes(ls)
		if total != wantTotal || len(got) != len(want) {
			t.Fatalf("%+v: got %v (total %d), want %v (total %d)", p, got, total, want, wantTotal)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%+v: got %v, want %v", p, got, want)
			}
		}
	}
	check(ListParams{Sort: "created_at", Desc: true, Limit: 10}, 5, "e-e", "d_d", "cc", "aa", "bb")
	check(ListParams{Sort: "code", Limit: 10}, 5, "aa", "bb", "cc", "d_d", "e-e")
	check(ListParams{Sort: "clicks", Desc: true, Limit: 2}, 5, "e-e", "d_d")
	check(ListParams{Sort: "clicks", Desc: true, Limit: 2, Offset: 2}, 5, "cc", "aa")
	check(ListParams{Sort: "clicks", Desc: true, Limit: 2, Offset: 4}, 5, "bb")
	check(ListParams{Query: "AA", Limit: 10}, 1, "aa")
	check(ListParams{Query: "site3", Limit: 10}, 1, "cc")
	check(ListParams{Query: "_", Limit: 10}, 1, "d_d") // _ and % are literal, not wildcards
	check(ListParams{Query: "%", Limit: 10}, 1, "e-e")
	check(ListParams{Query: "nothing", Limit: 10}, 0)
	check(ListParams{Sort: "id; DROP TABLE links", Limit: 1}, 5, "bb") // unknown sort falls back to created_at
}

func TestUpdateLink(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := New(openDB(t, filepath.Join(t.TempDir(), "u.db")), func() time.Time { return now })
	ctx := context.Background()
	a, _ := s.CreateLink(ctx, "a", "https://a.example")
	s.CreateLink(ctx, "b", "https://b.example")
	now = now.Add(time.Hour)
	code, url := "a2", "https://a2.example"
	l, err := s.UpdateLink(ctx, a.ID, &code, &url)
	if err != nil {
		t.Fatal(err)
	}
	if l.Code != "a2" || l.URL != url || !l.UpdatedAt.Equal(now) || !l.CreatedAt.Equal(a.CreatedAt) {
		t.Fatalf("%+v", l)
	}
	taken := "b"
	if _, err := s.UpdateLink(ctx, a.ID, &taken, nil); !errors.Is(err, ErrCodeTaken) {
		t.Fatalf("rename to taken code: %v", err)
	}
	if _, err := s.UpdateLink(ctx, 999, &code, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing link: %v", err)
	}
}

func TestSessions(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := New(openDB(t, filepath.Join(t.TempDir(), "s.db")), func() time.Time { return now })
	ctx := context.Background()
	h1, h2 := make([]byte, 32), make([]byte, 32)
	h2[0] = 1
	s.CreateSession(ctx, h1, now.Add(time.Hour))
	s.CreateSession(ctx, h2, now.Add(2*time.Hour))
	if _, err := s.SessionExpiry(ctx, h1); err != nil {
		t.Fatal(err)
	}
	now = now.Add(90 * time.Minute)
	if _, err := s.SessionExpiry(ctx, h1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session: %v", err)
	}
	if n, _ := s.DeleteExpiredSessions(ctx); n != 1 {
		t.Fatalf("deleted %d expired sessions", n)
	}
	h3 := make([]byte, 32)
	h3[0] = 3
	if err := s.SetAdminPasswordHash(ctx, "hash", &NewSession{TokenHash: h3, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionExpiry(ctx, h2); !errors.Is(err, ErrNotFound) {
		t.Fatal("other session survived an admin password change")
	}
	if _, err := s.SessionExpiry(ctx, h3); err != nil {
		t.Fatal("the kept session is missing")
	}
	if err := s.SetAdminPasswordHash(ctx, "hash2", nil); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountSessions(ctx); n != 0 {
		t.Fatalf("%d sessions after a reset", n)
	}
	if v, ok, _ := s.Setting(ctx, AdminPasswordKey); !ok || v != "hash2" {
		t.Fatalf("setting = %q, %v", v, ok)
	}
}
