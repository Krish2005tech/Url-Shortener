// Package store contains every SQL statement of the app. All statements are parameterized.
// Writes go through the single writer connection, reads through the reader pool.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"shortener/internal/db"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrCodeTaken = errors.New("this code is already taken")
	// ErrRejected means the database refused a value because of a CHECK constraint. The app
	// validates before writing, so this only happens if the two sets of rules disagree.
	ErrRejected = errors.New("the database rejected the value")
)

// Store wraps the database.
type Store struct {
	db  *db.DB
	now func() time.Time
}

// New returns a Store. now may be nil for time.Now.
func New(d *db.DB, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: d, now: now}
}

// Ping checks that the database answers.
func (s *Store) Ping(ctx context.Context) error {
	var one int
	return s.db.R.QueryRowContext(ctx, `SELECT 1`).Scan(&one)
}

func constraintErr(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() {
		case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
			return ErrCodeTaken
		case sqlite3.SQLITE_CONSTRAINT_CHECK:
			return ErrRejected
		}
	}
	return err
}

// Link is one short link.
type Link struct {
	ID         int64
	Code       string
	URL        string
	ClickCount int64
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

const linkColumns = `id, code, url, click_count, created_at, updated_at`

type scanner interface{ Scan(...any) error }

func scanLink(r scanner) (Link, error) {
	var l Link
	var created, updated string
	if err := r.Scan(&l.ID, &l.Code, &l.URL, &l.ClickCount, &created, &updated); err != nil {
		return Link{}, err
	}
	var err error
	if l.CreatedAt, err = db.ParseTime(created); err != nil {
		return Link{}, err
	}
	if l.UpdatedAt, err = db.ParseTime(updated); err != nil {
		return Link{}, err
	}
	return l, nil
}

// CreateLink inserts a link. It returns ErrCodeTaken if the code exists: the UNIQUE constraint
// decides, so two simultaneous requests for one code can never both succeed.
func (s *Store) CreateLink(ctx context.Context, code, url string) (Link, error) {
	now := db.FormatTime(s.now())
	row := s.db.W.QueryRowContext(ctx,
		`INSERT INTO links (code, url, created_at, updated_at) VALUES (?, ?, ?, ?) RETURNING `+linkColumns,
		code, url, now, now)
	l, err := scanLink(row)
	if err != nil {
		return Link{}, constraintErr(err)
	}
	return l, nil
}

// Target returns the id and URL for a code, for redirects.
func (s *Store) Target(ctx context.Context, code string) (id int64, url string, err error) {
	err = s.db.R.QueryRowContext(ctx, `SELECT id, url FROM links WHERE code = ?`, code).Scan(&id, &url)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", ErrNotFound
	}
	return id, url, err
}

// LinkByID returns one link.
func (s *Store) LinkByID(ctx context.Context, id int64) (Link, error) {
	l, err := scanLink(s.db.R.QueryRowContext(ctx, `SELECT `+linkColumns+` FROM links WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, ErrNotFound
	}
	return l, err
}

// Sort columns allowed in ListLinks. Only these names ever reach the SQL text.
var sortColumns = map[string]string{
	"code":       "code",
	"url":        "url",
	"created_at": "created_at",
	"updated_at": "updated_at",
	"clicks":     "click_count",
}

// ValidSort reports whether name is an allowed sort key.
func ValidSort(name string) bool { _, ok := sortColumns[name]; return ok }

// ListParams selects a page of links.
type ListParams struct {
	Query  string // matched against code and URL, ignoring case
	Sort   string // a key of sortColumns; default created_at
	Desc   bool
	Limit  int
	Offset int
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// ListLinks returns one page of links and the total number that match.
func (s *Store) ListLinks(ctx context.Context, p ListParams) ([]Link, int, error) {
	col, ok := sortColumns[p.Sort]
	if !ok {
		col = "created_at"
	}
	dir := "ASC"
	if p.Desc {
		dir = "DESC"
	}
	where, args := "", []any{}
	if q := strings.TrimSpace(p.Query); q != "" {
		pat := "%" + escapeLike(q) + "%"
		where = ` WHERE code LIKE ? ESCAPE '\' OR url LIKE ? ESCAPE '\'`
		args = append(args, pat, pat)
	}

	var total int
	if err := s.db.R.QueryRowContext(ctx, `SELECT count(*) FROM links`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	// id breaks ties, so pages never repeat or skip rows.
	q := fmt.Sprintf(`SELECT %s FROM links%s ORDER BY %s %s, id %s LIMIT ? OFFSET ?`, linkColumns, where, col, dir, dir)
	rows, err := s.db.R.QueryContext(ctx, q, append(args, p.Limit, p.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	links := []Link{}
	for rows.Next() {
		l, err := scanLink(rows)
		if err != nil {
			return nil, 0, err
		}
		links = append(links, l)
	}
	return links, total, rows.Err()
}

// UpdateLink changes the code and/or URL of a link. nil means "keep".
func (s *Store) UpdateLink(ctx context.Context, id int64, code, url *string) (Link, error) {
	sets, args := []string{}, []any{}
	if code != nil {
		sets, args = append(sets, "code = ?"), append(args, *code)
	}
	if url != nil {
		sets, args = append(sets, "url = ?"), append(args, *url)
	}
	if len(sets) == 0 {
		return s.LinkByID(ctx, id)
	}
	sets, args = append(sets, "updated_at = ?"), append(args, db.FormatTime(s.now()))
	args = append(args, id)
	row := s.db.W.QueryRowContext(ctx,
		`UPDATE links SET `+strings.Join(sets, ", ")+` WHERE id = ? RETURNING `+linkColumns, args...)
	l, err := scanLink(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, ErrNotFound
	}
	if err != nil {
		return Link{}, constraintErr(err)
	}
	return l, nil
}

// DeleteLink deletes a link and, through ON DELETE CASCADE, its clicks.
func (s *Store) DeleteLink(ctx context.Context, id int64) error {
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM links WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Click is one recorded visit.
type Click struct {
	LinkID       int64
	At           time.Time
	ReferrerHost string // empty when there was no referrer
}

// InsertClicks writes a batch of clicks in one transaction and raises each link's click_count.
// Clicks whose link has been deleted since they were queued are skipped. It returns how many
// were written.
func (s *Store) InsertClicks(ctx context.Context, clicks []Click) (int, error) {
	if len(clicks) == 0 {
		return 0, nil
	}
	tx, err := s.db.W.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	ins, err := tx.PrepareContext(ctx, `INSERT INTO clicks (link_id, clicked_at, referrer_host)
		SELECT ?1, ?2, ?3 WHERE EXISTS (SELECT 1 FROM links WHERE id = ?1)`)
	if err != nil {
		return 0, err
	}
	defer ins.Close()
	perLink := map[int64]int64{}
	written := 0
	for _, c := range clicks {
		var ref any
		if c.ReferrerHost != "" {
			ref = c.ReferrerHost
		}
		res, err := ins.ExecContext(ctx, c.LinkID, db.FormatTime(c.At), ref)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			perLink[c.LinkID]++
			written++
		}
	}
	for id, n := range perLink {
		if _, err := tx.ExecContext(ctx, `UPDATE links SET click_count = click_count + ? WHERE id = ?`, n, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return written, nil
}

// CountClicks returns how many click rows a link has.
func (s *Store) CountClicks(ctx context.Context, linkID int64) (int64, error) {
	var n int64
	err := s.db.R.QueryRowContext(ctx, `SELECT count(*) FROM clicks WHERE link_id = ?`, linkID).Scan(&n)
	return n, err
}

// Password setting keys.
const (
	MakePasswordKey  = "make_password_hash"
	AdminPasswordKey = "admin_password_hash"
)

// Setting returns a value from settings. ok is false if it is not set.
func (s *Store) Setting(ctx context.Context, key string) (value string, ok bool, err error) {
	err = s.db.R.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

func upsertSetting(ctx context.Context, x interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, key, value, now string) error {
	_, err := x.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, now)
	return err
}

// SetMakePasswordHash stores a new make password hash. It applies to the next request.
func (s *Store) SetMakePasswordHash(ctx context.Context, hash string) error {
	return upsertSetting(ctx, s.db.W, MakePasswordKey, hash, db.FormatTime(s.now()))
}

// NewSession is a session to create together with an admin password change.
type NewSession struct {
	TokenHash []byte
	ExpiresAt time.Time
}

// SetAdminPasswordHash stores a new admin password hash and, in the same transaction, ends every
// admin session. If keep is not nil, that one new session is created, so the person who changed
// the password stays signed in.
func (s *Store) SetAdminPasswordHash(ctx context.Context, hash string, keep *NewSession) error {
	tx, err := s.db.W.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := s.now()
	if err := upsertSetting(ctx, tx, AdminPasswordKey, hash, db.FormatTime(now)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions`); err != nil {
		return err
	}
	if keep != nil {
		if err := insertSession(ctx, tx, keep.TokenHash, now, keep.ExpiresAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func insertSession(ctx context.Context, x interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, tokenHash []byte, now, expires time.Time) error {
	_, err := x.ExecContext(ctx, `INSERT INTO sessions (token_hash, created_at, expires_at) VALUES (?, ?, ?)`,
		tokenHash, db.FormatTime(now), db.FormatTime(expires))
	return err
}

// CreateSession stores a new admin session.
func (s *Store) CreateSession(ctx context.Context, tokenHash []byte, expires time.Time) error {
	return insertSession(ctx, s.db.W, tokenHash, s.now(), expires)
}

// SessionExpiry returns when a session expires. It returns ErrNotFound if the session does not
// exist or has expired.
func (s *Store) SessionExpiry(ctx context.Context, tokenHash []byte) (time.Time, error) {
	var exp string
	err := s.db.R.QueryRowContext(ctx, `SELECT expires_at FROM sessions WHERE token_hash = ? AND expires_at > ?`,
		tokenHash, db.FormatTime(s.now())).Scan(&exp)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	if err != nil {
		return time.Time{}, err
	}
	return db.ParseTime(exp)
}

// DeleteSession ends one session. It is not an error if it does not exist.
func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.db.W.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

// DeleteExpiredSessions removes expired sessions and returns how many it removed.
func (s *Store) DeleteExpiredSessions(ctx context.Context) (int64, error) {
	res, err := s.db.W.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, db.FormatTime(s.now()))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CountSessions returns the number of stored sessions, expired or not.
func (s *Store) CountSessions(ctx context.Context) (int, error) {
	var n int
	err := s.db.R.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&n)
	return n, err
}
