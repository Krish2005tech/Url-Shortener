# go.krish.codes: personal URL shortener

A small, single-admin URL shortener. One Go binary contains the API, the redirects, the SQLite
database code and the built React pages. It runs on oracle1 behind the existing nginx.

| Path | What it is |
|---|---|
| `/make` | Make a short link (needs the **make** password) |
| `/admin` | Manage links and passwords (needs the **admin** password) |
| `/<code>` | 302 redirect to the original URL, `Cache-Control: no-store` |
| `/` | Redirects to `/make` |
| `/healthz` | `{"status":"ok"}` when the database answers |

Deployment is described in [HOW_TO_DEPLOY.md](HOW_TO_DEPLOY.md).

---

## Folder layout

```
main.go                    commands: serve, set-password, backup, version
internal/
  db/                      opens SQLite (1 writer + 4 readers), versioned migrations
  db/migrations/           0001_init.sql: links, clicks, settings, sessions
  rules/                   code and URL rules (shared by /make and /admin edits)
  store/                   every SQL statement, all parameterized
  auth/                    password rules, bcrypt with a concurrency limit, session tokens
  clicks/                  bounded click queue, batched writes, flush on shutdown
  server/                  HTTP routes, middleware, handlers, embedded pages
  cli/                     set-password prompt, backup
web/                       React + strict TypeScript + Vite; web/dist is embedded with go:embed
tools/loadgen/             load generator for the memory measurement
deploy/
  deploy.ps1               build from GitHub main, test, upload, restart, health check, roll back
  nginx/go.krish.codes     nginx site (port 80; certbot adds HTTPS)
  systemd/                 shortener.service, shortener-backup.service/.timer
```

Dependencies: `modernc.org/sqlite` (pure Go, so `CGO_ENABLED=0` works),
`golang.org/x/crypto` (bcrypt) and `golang.org/x/term` (password prompt without echo).
The frontend uses only `react` and `react-dom`, plus Vite and TypeScript to build.

`go.mod` asks for Go 1.26, because the current versions of those libraries need it. With the
default `GOTOOLCHAIN=auto`, an older local Go (1.24 here) downloads 1.26 by itself the first time.

---

## Build and test (Windows, PowerShell)

```powershell
cd D:\Personal\url_shortener\web
npm ci
npm run build          # type-checks (tsc) and writes web/dist
cd ..
go vet ./...
go test ./...          # or: go test -race ./...
```

`web/dist` must exist before building the Go program, because it is embedded.

Linux binary for oracle1:

```powershell
$env:CGO_ENABLED = '0'; $env:GOOS = 'linux'; $env:GOARCH = 'amd64'
go build -trimpath -ldflags '-s -w' -o bin/shortener .
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
```

`deploy\deploy.ps1` does all of this for you, from a clean clone of GitHub `main`, so only pushed
commits are deployed.

## Run it locally

```powershell
go build -o bin/shortener.exe .
.\bin\shortener.exe set-password make  -db .\local.db
.\bin\shortener.exe set-password admin -db .\local.db
.\bin\shortener.exe serve -dev -db .\local.db
```

Then open <http://localhost:8003/make>. `-dev` allows a non-Secure cookie over plain http and
the Vite dev server's origin. **Never use `-dev` on the server.**

To work on the pages with hot reload, keep the Go server running with `-dev` and also run
`npm run dev` in `web/`, then open <http://localhost:5173/make>. Vite passes `/api` to port 8003.

---

## Commands

Every command that touches the database refuses to run as root. On the server, always run it
as the service user, so the files keep the right owner:

```bash
sudo -u shortener /opt/shortener/shortener set-password make
sudo -u shortener /opt/shortener/shortener set-password admin
sudo -u shortener /opt/shortener/shortener backup
/opt/shortener/shortener version
```

| Command | Notes |
|---|---|
| `serve` | `-addr 127.0.0.1:8003`, `-db /var/lib/shortener/shortener.db`, `-public-url https://go.krish.codes`, `-bcrypt-cost 11`, `-session-ttl 168h`, `-dev` |
| `set-password make\|admin` | Asks twice without echo. Needs a real terminal (`ssh -t`); never reads arguments or pipes. 12-72 bytes, and the two passwords must differ. Applies at once to the running service. `admin` also signs out every admin session. |
| `backup` | `VACUUM INTO` a consistent copy, checked with `integrity_check`, into `-dir /var/lib/shortener/backups`. Deletes copies older than `-keep-days 14`. |
| `version` | Build version and Go version. |

**Forgot a password?** Run the same `set-password` command on the server. Nothing needs a
restart.

---

## How it behaves

### Codes

- A custom code is used **exactly** as typed: 1-8 characters from `A-Z a-z 0-9 - _`, case-sensitive.
  If it is taken or reserved you get an error. It is never replaced by a random code, and an
  existing link is never overwritten.
- Reserved, ignoring case: `make`, `admin`, `api`, `assets`, `healthz`.
- A blank code gets a random 7-character base62 code from `crypto/rand`. On a collision, or if it
  happens to spell a reserved word, it tries again (5 tries in total).
- The `UNIQUE` constraint on `links.code` decides which request gets a code, so two simultaneous
  requests for the same code can never both succeed. A `CHECK` constraint repeats the code rules
  and the reserved words inside the database.

### URLs

Only absolute `http://` or `https://` URLs with a host, at most 2048 characters. These are refused:
- `javascript:`, `data:`, `file:` and any other scheme
- relative URLs
- spaces, control characters and backslashes
- `user:password@` URLs
- non-ASCII host names: use the `xn--` form
- any link to `go.krish.codes` itself, ignoring case, a trailing dot or a port, because it would loop

The URL is stored as typed, apart from trimming surrounding spaces.

### Clicks

A redirect never waits for tracking. Each click (link id, UTC time and referrer **host** only, no
IP address) goes into an in-memory queue of 1024. A background writer stores the queue every 3
seconds, or as soon as 256 clicks are waiting, in one transaction.

- **Queue full:** the click is dropped and counted.
- **Link deleted while a click waits:** the click is skipped and counted.
- **SIGTERM:** the queue is written out before the program exits.
- **HEAD requests:** not counted.

The counters are shown under Admin → Settings.

Clicks point at the link **id**, not the code, so renaming a code keeps its history. The old code
returns 404 at once. Deleting a link deletes its clicks, and the code is free again. Link ids are
never reused (`AUTOINCREMENT`).

### Passwords and sessions

- **Storage:** only bcrypt hashes are stored, in `settings` (cost 11).
- **Limits:** one bcrypt check runs at a time and up to 4 more wait, for at most 3 seconds.
  Anything beyond that gets `429 too_busy`, so a burst of login attempts cannot take the CPU.
  nginx also rate-limits `/api/make` and `/api/admin/login`.
- **Unset password:** if a password is not set, the related action is refused
  (`503 password_not_set`). There is no default.
- **Admin sign-in:**
  - The token is 32 random bytes, and the `sessions` table keeps only its SHA-256.
  - The cookie is `__Host-sid`: HttpOnly, Secure, SameSite=Strict, and it expires after 7 days.
  - Changing the admin password in `/admin` (it asks for the current one) signs out every other
    session. `set-password admin` on the server signs out all of them.
- **Make password:** a change applies to the next request.
- **In the browser:** passwords are kept only in page memory. They are never stored or put in a URL.

### Other protections

- Every POST, PUT, PATCH and DELETE must carry `Origin: https://go.krish.codes`.
  JSON bodies are capped at 16 KiB, and unknown fields are refused.
- **Server timeouts:** 5 s for headers, 10 s to read, 15 s to write, 60 s idle. Headers are capped at 16 KiB.
- **Headers:**
  - a strict `Content-Security-Policy` (`script-src 'self'`, no inline code, `frame-ancestors 'none'`)
  - `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy`, `Cross-Origin-*-Policy` and `Permissions-Policy`
  - HSTS without `includeSubDomains`, so the other krish.codes sites are not affected
- **Logs:** each request logs only its method, path (never the query), status and duration.
  Never bodies, cookies, tokens, passwords or IP addresses.
- **SQLite settings:** every connection uses WAL, `busy_timeout=5000` and `foreign_keys=ON`. All
  writes go through one connection; reads use a pool of 4.

---

## API

All errors look like `{"error": {"code": "code_taken", "message": "This code is already taken. …"}}`.

| Method and path | Body | Success |
|---|---|---|
| `POST /api/make` | `{"url", "code" (may be ""), "password"}` | `201 {"link"}` |
| `POST /api/admin/login` | `{"password"}` | `200 {"expires_at"}` + cookie |
| `POST /api/admin/logout` | none | `204` |
| `GET /api/admin/session` | none | `200 {"expires_at", "clicks": {queued, written, dropped, skipped}}` |
| `GET /api/admin/links?q=&sort=&order=&page=&per_page=` | none | `200 {"links", "total", "page", "per_page"}` |
| `PATCH /api/admin/links/{id}` | `{"code"?, "url"?}` | `200 {"link"}` |
| `DELETE /api/admin/links/{id}` | none | `204` |
| `PUT /api/admin/passwords/make` | `{"new_password"}` | `204` |
| `PUT /api/admin/passwords/admin` | `{"current_password", "new_password"}` | `200 {"expires_at"}` + new cookie |
| `GET /healthz` | none | `200 {"status":"ok"}` |

- **Sorting:** `sort` is `code`, `url`, `created_at` (the default), `updated_at` or `clicks`, and
  `order` is `asc` or `desc` (the default).
- **Pages:** `per_page` is 1-100, 25 by default.
- **Link fields:** `id`, `code`, `url`, `short_url`, `click_count`, and `created_at` and
  `updated_at` as UTC ISO times. The pages show them in the browser's local time.

| Error code | Status | When |
|---|---|---|
| `invalid_json` | 400 / 415 | Not JSON, unknown field, or not `application/json` |
| `body_too_large` | 413 | Over 16 KiB |
| `invalid_request` | 400 | Bad query parameter, or an edit with nothing to change |
| `invalid_url` / `self_link` | 400 | URL rules |
| `invalid_code` / `code_reserved` | 400 | Code rules |
| `code_taken` | 409 | The code exists |
| `code_generation_failed` | 500 | 5 random codes in a row were taken |
| `password_required` | 401 / 400 | Empty password |
| `wrong_password` | 401 (403 for the current admin password) | |
| `password_not_set` | 503 | Run `set-password` |
| `invalid_password_length` / `passwords_must_differ` | 400 | New password rules |
| `unauthorized` | 401 | No valid admin session |
| `bad_origin` | 403 | Missing or foreign `Origin` |
| `too_busy` | 429 | Too many bcrypt checks at once |
| `rate_limited` | 429 | nginx `limit_req` |
| `not_found` | 404 | Unknown API path or link id |
| `internal` | 500 | See `journalctl -u shortener` |

---

## Database

`/var/lib/shortener/shortener.db` (mode 0700 folder, owned by `shortener`). Migrations live in
`internal/db/migrations/NNNN_name.sql`. They run at start-up, each in its own transaction, and
are recorded in `schema_migrations`. A binary refuses to start on a database whose schema is
newer than it knows. That matters when rolling back, see HOW_TO_DEPLOY.md.

Tables: `links`, `clicks` (`link_id` → `links.id ON DELETE CASCADE`), `settings` (the two bcrypt
hashes) and `sessions` (SHA-256 of each token and its expiry). All times are UTC text such as
`2026-12-25T10:30:00.000Z`.

---

## Tests

`go test ./...` covers:

| Requirement | Test |
|---|---|
| Custom code used exactly; blank code gets a random one | `server.TestCustomCodeUsedExactly`, `TestBlankCodeIsRandom` |
| Taken, reserved, invalid and 9-character codes refused, original untouched | `server.TestRejectedCodes`, `rules.TestCheckCode`, `store.TestDatabaseRefusesBadCodes` |
| Two simultaneous requests for one code: exactly one wins | `server.TestSimultaneousSameCode`, `store.TestSameCodeFromTwoConnections` |
| Random collision and retry (also reserved words, and giving up) | `server.TestRandomCollisionRetries`, `TestRandomGivesUpAfterAttempts` |
| URL rules incl. `javascript:` and self-links | `rules.TestCheckURL`, `server.TestURLValidation` |
| Wrong, missing and unset passwords | `server.TestMakePasswordChecks`, `TestUnsetPasswordsRefuse`, `TestLoginChecks`, `auth.TestVerify` |
| The make password cannot reach any admin endpoint | `server.TestMakePasswordCannotAccessAdmin`, `auth.TestPasswordsMustDiffer` |
| A changed make password works at once, the old one stops | `server.TestChangedMakePasswordAppliesAtOnce`, `cli.TestSetPasswordReachesAnotherConnection` |
| Session expiry, logout, sign-out after an admin password change or reset | `server.TestSessionExpiry`, `TestLogout`, `TestAdminPasswordChangeSignsOutOthers`, `TestAdminResetFromServerEndsAllSessions` |
| Editing a code keeps its clicks; the old code returns 404 | `server.TestEditCodeKeepsClicks` |
| Clicks are written on shutdown; deleted links; full queue drops without blocking | `clicks.TestCloseFlushesQueuedClicks`, `TestDeletedLinkWhileQueued`, `TestFullQueueDropsWithoutBlocking` |
| Backup while WAL is active, restore, 14-day pruning | `cli.TestBackupWhileWALActiveAndRestore`, `TestBackupPrune` |
| Origin check, body limit, security headers, cookie flags, bcrypt limit | `server.TestOriginCheck`, `TestBodyLimitsAndJSON`, `TestSecurityHeaders`, `TestLoginChecks`, `TestBcryptBusy`, `auth.TestHasherLimitsConcurrency` |
