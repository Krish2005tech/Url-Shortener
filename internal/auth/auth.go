// Package auth checks and changes the two passwords and makes admin session tokens.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"golang.org/x/crypto/bcrypt"

	"shortener/internal/store"
)

const (
	MinPasswordBytes = 12
	MaxPasswordBytes = 72 // bcrypt ignores everything after 72 bytes
	DefaultCost      = 11
)

var (
	ErrPasswordLength = fmt.Errorf("the password must be %d to %d bytes long", MinPasswordBytes, MaxPasswordBytes)
	ErrNotSet         = errors.New("this password has not been set on the server")
	ErrWrong          = errors.New("wrong password")
	ErrBusy           = errors.New("too many password checks at once; try again in a few seconds")
	ErrSameAsOther    = errors.New("the make and admin passwords must be different")
)

// CheckLength enforces the 12-72 byte rule.
func CheckLength(pw string) error {
	if len(pw) < MinPasswordBytes || len(pw) > MaxPasswordBytes {
		return ErrPasswordLength
	}
	return nil
}

// Hasher runs bcrypt with a limit on how many hashes run at once, so a burst of login attempts
// cannot take all the CPU. Requests beyond the limit wait up to maxWait in a short queue; when
// the queue is full they fail at once with ErrBusy.
type Hasher struct {
	cost    int
	running chan struct{} // capacity = how many bcrypt operations may run at once
	queue   chan struct{} // capacity = running + how many may wait
	maxWait time.Duration
}

// NewHasher returns a Hasher. concurrent must be at least 1.
func NewHasher(cost, concurrent, waiting int, maxWait time.Duration) *Hasher {
	return &Hasher{
		cost:    cost,
		running: make(chan struct{}, concurrent),
		queue:   make(chan struct{}, concurrent+waiting),
		maxWait: maxWait,
	}
}

func (h *Hasher) acquire(ctx context.Context) (func(), error) {
	select {
	case h.queue <- struct{}{}:
	default:
		return nil, ErrBusy
	}
	t := time.NewTimer(h.maxWait)
	defer t.Stop()
	select {
	case h.running <- struct{}{}:
		return func() { <-h.running; <-h.queue }, nil
	case <-t.C:
		<-h.queue
		return nil, ErrBusy
	case <-ctx.Done():
		<-h.queue
		return nil, ctx.Err()
	}
}

// Hash returns the bcrypt hash of pw.
func (h *Hasher) Hash(ctx context.Context, pw string) (string, error) {
	release, err := h.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	b, err := bcrypt.GenerateFromPassword([]byte(pw), h.cost)
	return string(b), err
}

// Matches reports whether pw matches hash.
func (h *Hasher) Matches(ctx context.Context, hash, pw string) (bool, error) {
	release, err := h.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	err = bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw))
	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return false, nil
	}
	return err == nil, err
}

// Kind names one of the two passwords.
type Kind string

const (
	Make  Kind = "make"
	Admin Kind = "admin"
)

func (k Kind) key() string {
	if k == Admin {
		return store.AdminPasswordKey
	}
	return store.MakePasswordKey
}

func (k Kind) other() Kind {
	if k == Admin {
		return Make
	}
	return Admin
}

// ParseKind accepts "make" or "admin".
func ParseKind(s string) (Kind, error) {
	switch Kind(s) {
	case Make, Admin:
		return Kind(s), nil
	}
	return "", fmt.Errorf("unknown password %q: use make or admin", s)
}

// Passwords reads the hashes from the database on every check, so a change made by another
// process (the set-password command) applies to the very next request.
type Passwords struct {
	Store  *store.Store
	Hasher *Hasher
}

// Verify checks pw against the stored hash. It returns ErrNotSet, ErrWrong, ErrBusy or nil.
func (p *Passwords) Verify(ctx context.Context, k Kind, pw string) error {
	hash, ok, err := p.Store.Setting(ctx, k.key())
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotSet
	}
	if pw == "" || len(pw) > MaxPasswordBytes {
		return ErrWrong // no hash work for input that can never match
	}
	match, err := p.Hasher.Matches(ctx, hash, pw)
	if err != nil {
		return err
	}
	if !match {
		return ErrWrong
	}
	return nil
}

// Set validates and stores a new password. Setting the admin password ends every admin session;
// if keep is not nil, that one new session is created in the same transaction.
func (p *Passwords) Set(ctx context.Context, k Kind, pw string, keep *store.NewSession) error {
	if err := CheckLength(pw); err != nil {
		return err
	}
	// The two passwords must differ, or the make password would open /admin.
	if otherHash, ok, err := p.Store.Setting(ctx, k.other().key()); err != nil {
		return err
	} else if ok {
		same, err := p.Hasher.Matches(ctx, otherHash, pw)
		if err != nil {
			return err
		}
		if same {
			return ErrSameAsOther
		}
	}
	hash, err := p.Hasher.Hash(ctx, pw)
	if err != nil {
		return err
	}
	if k == Admin {
		return p.Store.SetAdminPasswordHash(ctx, hash, keep)
	}
	return p.Store.SetMakePasswordHash(ctx, hash)
}

// NewToken returns a random session token for the cookie and its SHA-256 hash for the database.
func NewToken() (token string, hash []byte, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, HashToken(token), nil
}

// HashToken returns the SHA-256 of a token, which is what the sessions table stores.
func HashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}
