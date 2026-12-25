package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"shortener/internal/auth"
	"shortener/internal/db"
	"shortener/internal/store"
)

func TestSetPasswordReachesAnotherConnection(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "live.db")
	// The "running service": its own connection to the file.
	live, err := db.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	live.Migrate(ctx)
	st := store.New(live, nil)
	p := &auth.Passwords{Store: st, Hasher: auth.NewHasher(bcrypt.MinCost, 1, 0, time.Second)}
	tok := make([]byte, 32)
	st.CreateSession(ctx, tok, time.Now().Add(time.Hour))

	if err := SetPassword(ctx, file, auth.Admin, "from-the-command", bcrypt.MinCost); err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(ctx, auth.Admin, "from-the-command"); err != nil {
		t.Fatalf("the service does not see the new password: %v", err)
	}
	if _, err := st.SessionExpiry(ctx, tok); err == nil {
		t.Fatal("an admin session survived set-password admin")
	}
	if err := SetPassword(ctx, file, auth.Make, "from-the-command", bcrypt.MinCost); err == nil {
		t.Fatal("make was allowed to equal admin")
	}
	if err := SetPassword(ctx, file, auth.Make, "short", bcrypt.MinCost); err == nil {
		t.Fatal("a short password was accepted")
	}
}

func TestPromptNeedsTerminal(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "notatty")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := PromptPassword(auth.Make, f, os.Stderr); err == nil {
		t.Fatal("read a password from a file")
	}
}

func TestBackupWhileWALActiveAndRestore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	file := filepath.Join(dir, "shortener.db")
	live, err := db.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	live.Migrate(ctx)
	st := store.New(live, nil)
	l, _ := st.CreateLink(ctx, "abc", "https://example.com")
	st.InsertClicks(ctx, []store.Click{{LinkID: l.ID, At: time.Now()}})
	st.CreateLink(ctx, "def", "https://example.org")
	// The writes are in the WAL file, not yet in the main file: a plain copy would miss them.
	if fi, err := os.Stat(file + "-wal"); err != nil || fi.Size() == 0 {
		t.Fatalf("expected a non-empty WAL: %v", err)
	}

	backups := filepath.Join(dir, "backups")
	now := time.Date(2026, 12, 25, 3, 30, 0, 0, time.UTC)
	res, err := Backup(ctx, file, backups, 14, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Links != 2 || filepath.Base(res.File) != "shortener-20261225T033000Z.db" {
		t.Fatalf("%+v", res)
	}
	if _, err := os.Stat(res.File + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("the .tmp file was left behind")
	}

	// Restore: the backup is a complete database on its own.
	restored, err := db.Open(res.File)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if v, err := restored.Migrate(ctx); err != nil || len(v) != 0 {
		t.Fatalf("restored schema needs migrations %v: %v", v, err)
	}
	rs := store.New(restored, nil)
	_, u, err := rs.Target(ctx, "abc")
	if err != nil || u != "https://example.com" {
		t.Fatalf("restored link: %q %v", u, err)
	}
	got, _ := rs.LinkByID(ctx, l.ID)
	if got.ClickCount != 1 {
		t.Fatalf("restored click_count = %d", got.ClickCount)
	}
	if _, err := Backup(ctx, file, backups, 14, now); err == nil {
		t.Fatal("a second backup with the same name overwrote the first")
	}
}

func TestBackupPrune(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	file := filepath.Join(dir, "shortener.db")
	d, _ := db.Open(file)
	d.Migrate(ctx)
	d.Close()
	backups := filepath.Join(dir, "backups")
	os.MkdirAll(backups, 0o700)
	keep := []string{"shortener-20261212T033000Z.db", "notes.txt", "shortener-latest.db", "shortener-20261224T120000Z.db.tmp"}
	old := []string{"shortener-20261210T033000Z.db", "shortener-20261101T000000Z.db", "shortener-20261220T033000Z.db.tmp"}
	for _, n := range append(keep, old...) {
		os.WriteFile(filepath.Join(backups, n), []byte("x"), 0o600)
	}
	res, err := Backup(ctx, file, backups, 14, time.Date(2026, 12, 25, 3, 30, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Removed) != len(old) {
		t.Fatalf("removed %v", res.Removed)
	}
	for _, n := range keep {
		if _, err := os.Stat(filepath.Join(backups, n)); err != nil {
			t.Fatalf("%s was removed", n)
		}
	}
	for _, n := range old {
		if _, err := os.Stat(filepath.Join(backups, n)); !os.IsNotExist(err) {
			t.Fatalf("%s was kept", n)
		}
	}
}
