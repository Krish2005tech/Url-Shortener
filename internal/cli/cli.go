// Package cli implements the set-password and backup commands.
package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/term"

	"shortener/internal/auth"
	"shortener/internal/db"
	"shortener/internal/store"
)

// RefuseRoot stops a command from running as root. Files that root creates next to the database
// (the -wal and -shm files, backups) would belong to root, and the service could no longer use them.
func RefuseRoot(command string) error {
	if os.Geteuid() == 0 {
		return fmt.Errorf("do not run this as root. Run it as the service user:\n  sudo -u shortener /opt/shortener/shortener %s", command)
	}
	return nil
}

// PromptPassword asks for a new password twice on the terminal without echoing it.
// Passwords are never read from arguments, environment variables or pipes.
func PromptPassword(kind auth.Kind, in *os.File, out io.Writer) (string, error) {
	fd := int(in.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("set-password needs an interactive terminal (passwords are never read from arguments or pipes); with ssh, use ssh -t")
	}
	fmt.Fprintf(out, "New %s password (%d-%d bytes): ", kind, auth.MinPasswordBytes, auth.MaxPasswordBytes)
	first, err := term.ReadPassword(fd)
	fmt.Fprintln(out)
	if err != nil {
		return "", err
	}
	if err := auth.CheckLength(string(first)); err != nil {
		return "", fmt.Errorf("%w (that was %d bytes)", err, len(first))
	}
	fmt.Fprintf(out, "Repeat the %s password: ", kind)
	second, err := term.ReadPassword(fd)
	fmt.Fprintln(out)
	if err != nil {
		return "", err
	}
	if string(first) != string(second) {
		return "", errors.New("the two passwords are not the same; nothing was changed")
	}
	return string(first), nil
}

// SetPassword stores a new password in the database at dbPath. The running service reads the
// hash on every check, so the change applies at once. Setting the admin password ends every
// admin session.
func SetPassword(ctx context.Context, dbPath string, kind auth.Kind, pw string, cost int) error {
	d, err := db.Open(dbPath)
	if err != nil {
		return err
	}
	defer d.Close()
	if _, err := d.Migrate(ctx); err != nil {
		return err
	}
	p := &auth.Passwords{Store: store.New(d, nil), Hasher: auth.NewHasher(cost, 1, 0, time.Second)}
	return p.Set(ctx, kind, pw, nil)
}

const (
	backupPrefix = "shortener-"
	backupSuffix = ".db"
	backupStamp  = "20060102T150405Z"
)

// BackupResult describes one backup run.
type BackupResult struct {
	File    string
	Links   int
	Removed []string
}

// Backup writes a consistent copy of the live database into dir with VACUUM INTO, which reads
// one snapshot even while the service writes (copying the file would miss what is still in the
// WAL). The copy is checked with integrity_check before it gets its final name. Backups older
// than keepDays are then deleted.
func Backup(ctx context.Context, dbPath, dir string, keepDays int, now time.Time) (BackupResult, error) {
	var res BackupResult
	if keepDays < 1 {
		return res, errors.New("keep-days must be at least 1")
	}
	if _, err := os.Stat(dbPath); err != nil {
		return res, fmt.Errorf("no database to back up: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return res, err
	}
	name := backupPrefix + now.UTC().Format(backupStamp) + backupSuffix
	final := filepath.Join(dir, name)
	tmp := final + ".tmp"
	if _, err := os.Stat(final); err == nil {
		return res, fmt.Errorf("%s already exists", final)
	}
	os.Remove(tmp) // left over from a run that was killed

	d, err := db.Open(dbPath)
	if err != nil {
		return res, err
	}
	_, err = d.W.ExecContext(ctx, `VACUUM INTO ?`, tmp)
	d.Close()
	if err != nil {
		os.Remove(tmp)
		return res, fmt.Errorf("VACUUM INTO: %w", err)
	}

	links, err := checkCopy(ctx, tmp)
	if err != nil {
		os.Remove(tmp)
		return res, fmt.Errorf("the new backup failed its check, so it was deleted: %w", err)
	}
	if err := syncFile(tmp); err != nil {
		os.Remove(tmp)
		return res, err
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return res, err
	}
	syncDir(dir)
	res.File, res.Links = final, links

	removed, err := prune(dir, keepDays, now)
	res.Removed = removed
	return res, err
}

// checkCopy opens a backup read-only, runs integrity_check and counts its links.
func checkCopy(ctx context.Context, file string) (int, error) {
	c, err := sql.Open("sqlite", file+"?_pragma=query_only(1)")
	if err != nil {
		return 0, err
	}
	defer c.Close()
	var result string
	if err := c.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&result); err != nil {
		return 0, err
	}
	if result != "ok" {
		return 0, fmt.Errorf("integrity_check: %s", result)
	}
	var fk int
	rows, err := c.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		fk++
	}
	rows.Close()
	if fk > 0 {
		return 0, fmt.Errorf("foreign_key_check found %d problems", fk)
	}
	var links int
	if err := c.QueryRowContext(ctx, `SELECT count(*) FROM links`).Scan(&links); err != nil {
		return 0, err
	}
	return links, nil
}

func syncFile(name string) error {
	f, err := os.OpenFile(name, os.O_RDWR, 0) // Windows can only sync a file opened for writing
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// syncDir makes the rename durable on Linux. Windows cannot sync a directory; that is fine there.
func syncDir(dir string) {
	if f, err := os.Open(dir); err == nil {
		f.Sync()
		f.Close()
	}
}

// prune deletes backups older than keepDays, judged by the time in their name, and leftover
// .tmp files older than a day. It never touches other files.
func prune(dir string, keepDays int, now time.Time) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	cutoff := now.Add(-time.Duration(keepDays) * 24 * time.Hour)
	var removed []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, backupPrefix) {
			continue
		}
		stampText, isTmp := strings.TrimPrefix(name, backupPrefix), false
		if strings.HasSuffix(stampText, backupSuffix+".tmp") {
			stampText, isTmp = strings.TrimSuffix(stampText, backupSuffix+".tmp"), true
		} else if strings.HasSuffix(stampText, backupSuffix) {
			stampText = strings.TrimSuffix(stampText, backupSuffix)
		} else {
			continue
		}
		stamp, err := time.Parse(backupStamp, stampText)
		if err != nil {
			continue
		}
		limit := cutoff
		if isTmp {
			limit = now.Add(-24 * time.Hour)
		}
		if stamp.Before(limit) {
			if err := os.Remove(filepath.Join(dir, name)); err != nil {
				return removed, err
			}
			removed = append(removed, name)
		}
	}
	sort.Strings(removed)
	return removed, nil
}
