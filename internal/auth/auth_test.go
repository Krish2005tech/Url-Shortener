package auth

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"shortener/internal/db"
	"shortener/internal/store"
)

func newPasswords(t *testing.T) *Passwords {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return &Passwords{Store: store.New(d, nil), Hasher: NewHasher(bcrypt.MinCost, 1, 4, time.Second)}
}

func TestCheckLength(t *testing.T) {
	for n, ok := range map[int]bool{0: false, 11: false, 12: true, 40: true, 72: true, 73: false} {
		if err := CheckLength(strings.Repeat("x", n)); (err == nil) != ok {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
	// Bytes, not characters: 18 four-byte characters = 72 bytes is fine, 19 is not.
	if err := CheckLength(strings.Repeat("😀", 18)); err != nil {
		t.Error(err)
	}
	if err := CheckLength(strings.Repeat("😀", 19)); err == nil {
		t.Error("76 bytes accepted")
	}
}

func TestVerify(t *testing.T) {
	p := newPasswords(t)
	ctx := context.Background()
	if err := p.Verify(ctx, Make, "anything long enough"); !errors.Is(err, ErrNotSet) {
		t.Fatalf("unset: %v", err)
	}
	if err := p.Set(ctx, Make, "make-password-1", nil); err != nil {
		t.Fatal(err)
	}
	if err := p.Verify(ctx, Make, "make-password-1"); err != nil {
		t.Fatalf("right password: %v", err)
	}
	for _, wrong := range []string{"", "make-password-2", "MAKE-PASSWORD-1", strings.Repeat("x", 200)} {
		if err := p.Verify(ctx, Make, wrong); !errors.Is(err, ErrWrong) {
			t.Fatalf("Verify(%q) = %v", wrong, err)
		}
	}
	if err := p.Verify(ctx, Admin, "make-password-1"); !errors.Is(err, ErrNotSet) {
		t.Fatalf("admin unset: %v", err)
	}
	v, _, _ := p.Store.Setting(ctx, store.MakePasswordKey)
	if !strings.HasPrefix(v, "$2a$") || strings.Contains(v, "make-password-1") {
		t.Fatalf("stored value is not a bcrypt hash: %q", v)
	}
}

func TestPasswordsMustDiffer(t *testing.T) {
	p := newPasswords(t)
	ctx := context.Background()
	if err := p.Set(ctx, Admin, "the-same-password", nil); err != nil {
		t.Fatal(err)
	}
	if err := p.Set(ctx, Make, "the-same-password", nil); !errors.Is(err, ErrSameAsOther) {
		t.Fatalf("make = admin: %v", err)
	}
	if err := p.Set(ctx, Make, "a-different-one", nil); err != nil {
		t.Fatal(err)
	}
	if err := p.Set(ctx, Admin, "a-different-one", nil); !errors.Is(err, ErrSameAsOther) {
		t.Fatalf("admin = make: %v", err)
	}
	if err := p.Set(ctx, Make, "short", nil); !errors.Is(err, ErrPasswordLength) {
		t.Fatalf("short: %v", err)
	}
}

func TestHasherLimitsConcurrency(t *testing.T) {
	h := NewHasher(bcrypt.MinCost, 1, 1, 50*time.Millisecond)
	ctx := context.Background()
	// Take the only running slot and the only waiting slot by hand.
	r1, err := h.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	var waitErr error
	go func() { defer wg.Done(); _, waitErr = h.acquire(ctx) }()
	time.Sleep(10 * time.Millisecond)
	// Queue full: refused immediately.
	start := time.Now()
	if _, err := h.Matches(ctx, "x", "y"); !errors.Is(err, ErrBusy) {
		t.Fatalf("third: %v", err)
	}
	if time.Since(start) > 20*time.Millisecond {
		t.Fatal("a full queue should refuse at once")
	}
	wg.Wait() // the waiter gives up after maxWait
	if !errors.Is(waitErr, ErrBusy) {
		t.Fatalf("waiter: %v", waitErr)
	}
	r1()
	if _, err := h.Hash(ctx, "now there is room"); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestNewToken(t *testing.T) {
	tok, hash, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 43 || len(hash) != 32 {
		t.Fatalf("token %d chars, hash %d bytes", len(tok), len(hash))
	}
	tok2, _, _ := NewToken()
	if tok == tok2 {
		t.Fatal("two equal tokens")
	}
	if string(HashToken(tok)) != string(hash) {
		t.Fatal("HashToken disagrees")
	}
}
