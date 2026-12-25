-- Version 1: links, clicks, settings and admin sessions.
-- All times are UTC text in the form 2026-12-25T10:30:00.000Z (see db.TimeFormat).

-- AUTOINCREMENT: a deleted link's id is never given to a new link, so a click that was still
-- queued for the deleted link can never be counted for a different one.
CREATE TABLE links (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  -- The default BINARY collation makes codes case-sensitive: "abc" and "ABC" are different.
  -- These checks repeat the rules in internal/rules, so the database itself refuses bad codes.
  code        TEXT    NOT NULL UNIQUE
              CHECK (length(code) BETWEEN 1 AND 8
                     AND code NOT GLOB '*[^A-Za-z0-9_-]*'
                     AND lower(code) NOT IN ('make', 'admin', 'api', 'assets', 'healthz')),
  url         TEXT    NOT NULL CHECK (length(url) BETWEEN 1 AND 2048),
  click_count INTEGER NOT NULL DEFAULT 0 CHECK (click_count >= 0),
  created_at  TEXT    NOT NULL,
  updated_at  TEXT    NOT NULL
) STRICT;

-- Clicks point at the link id, not the code, so history survives a code change.
-- Deleting a link deletes its clicks.
CREATE TABLE clicks (
  id            INTEGER PRIMARY KEY,
  link_id       INTEGER NOT NULL REFERENCES links (id) ON DELETE CASCADE,
  clicked_at    TEXT    NOT NULL,
  referrer_host TEXT
) STRICT;

CREATE INDEX clicks_link_time ON clicks (link_id, clicked_at);

-- Only bcrypt hashes are stored here, never passwords.
CREATE TABLE settings (
  key        TEXT PRIMARY KEY CHECK (key IN ('make_password_hash', 'admin_password_hash')),
  value      TEXT NOT NULL,
  updated_at TEXT NOT NULL
) STRICT;

-- Admin sessions. Only the SHA-256 of the cookie token is stored.
CREATE TABLE sessions (
  token_hash BLOB PRIMARY KEY CHECK (length(token_hash) = 32),
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
) STRICT;

CREATE INDEX sessions_expires ON sessions (expires_at);
