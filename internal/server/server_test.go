package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/crypto/bcrypt"

	"shortener/internal/auth"
	"shortener/internal/clicks"
	"shortener/internal/db"
	"shortener/internal/rules"
	"shortener/internal/store"
)

const (
	origin_   = "https://go.krish.codes"
	makePW    = "make-password-123"
	adminPW   = "admin-password-456"
	sessionTT = 7 * 24 * time.Hour
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type env struct {
	t     *testing.T
	h     http.Handler
	store *store.Store
	pw    *auth.Passwords
	rec   *clicks.Recorder
	clock *clock
}

type envOpt struct {
	random   io.Reader
	dev      bool
	noPWs    bool
	interval time.Duration
}

func newEnv(t *testing.T, o envOpt) *env {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)}
	st := store.New(d, c.Now)
	pw := &auth.Passwords{Store: st, Hasher: auth.NewHasher(bcrypt.MinCost, 1, 8, 5*time.Second)}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if o.interval == 0 {
		o.interval = time.Hour
	}
	rec := clicks.New(st, 100, 1000, o.interval, log)
	t.Cleanup(func() { rec.Close(context.Background()) })
	pub, _ := url.Parse(origin_)
	srv, err := New(Options{
		Config: Config{PublicURL: pub, Dev: o.dev, ExtraOrigins: []string{"http://localhost:5173"}, SessionTTL: sessionTT},
		Store:  st, Passwords: pw, Clicks: rec, Log: log, Now: c.Now, Random: o.random,
		Static: fstest.MapFS{
			"index.html":         {Data: []byte("<!doctype html><title>app</title>")},
			"assets/app-1234.js": {Data: []byte("console.log(1)")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, h: srv.Handler(), store: st, pw: pw, rec: rec, clock: c}
	if !o.noPWs {
		ctx := context.Background()
		if err := pw.Set(ctx, auth.Make, makePW, nil); err != nil {
			t.Fatal(err)
		}
		if err := pw.Set(ctx, auth.Admin, adminPW, nil); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

type req struct {
	method, path string
	body         any    // marshalled to JSON unless it is a string
	cookie       string // value of the session cookie
	origin       *string
	header       map[string]string
}

func (e *env) do(r req) *httptest.ResponseRecorder {
	e.t.Helper()
	var body io.Reader
	switch b := r.body.(type) {
	case nil:
	case string:
		body = strings.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		body = bytes.NewReader(j)
	}
	hr := httptest.NewRequest(r.method, "https://go.krish.codes"+r.path, body)
	if r.method != http.MethodGet && r.method != http.MethodHead {
		o := origin_
		if r.origin != nil {
			o = *r.origin
		}
		if o != "" {
			hr.Header.Set("Origin", o)
		}
		if body != nil {
			hr.Header.Set("Content-Type", "application/json")
		}
	}
	if r.cookie != "" {
		hr.AddCookie(&http.Cookie{Name: "__Host-sid", Value: r.cookie})
	}
	for k, v := range r.header {
		hr.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, hr)
	return w
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var v struct {
		Error struct{ Code, Message string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("not a JSON error (%d): %s", w.Code, w.Body.String())
	}
	if v.Error.Message == "" {
		t.Fatalf("error without a message: %s", w.Body.String())
	}
	return v.Error.Code
}

func wantErr(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body.String())
	}
	if got := errCode(t, w); got != code {
		t.Fatalf("error code %q, want %q", got, code)
	}
}

type linkResp struct {
	Link linkJSON `json:"link"`
}

func (e *env) make(url, code string) (*httptest.ResponseRecorder, linkJSON) {
	e.t.Helper()
	w := e.do(req{method: "POST", path: "/api/make", body: map[string]string{"url": url, "code": code, "password": makePW}})
	var lr linkResp
	if w.Code == http.StatusCreated {
		json.Unmarshal(w.Body.Bytes(), &lr)
	}
	return w, lr.Link
}

func (e *env) mustMake(url, code string) linkJSON {
	e.t.Helper()
	w, l := e.make(url, code)
	if w.Code != http.StatusCreated {
		e.t.Fatalf("make %q: %d %s", code, w.Code, w.Body.String())
	}
	return l
}

func sessionCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == "__Host-sid" || c.Name == "sid" {
			return c
		}
	}
	t.Fatalf("no session cookie in %v", w.Header())
	return nil
}

func (e *env) login(pw string) *httptest.ResponseRecorder {
	return e.do(req{method: "POST", path: "/api/admin/login", body: map[string]string{"password": pw}})
}

func (e *env) mustLogin() string {
	e.t.Helper()
	w := e.login(adminPW)
	if w.Code != http.StatusOK {
		e.t.Fatalf("login: %d %s", w.Code, w.Body.String())
	}
	return sessionCookie(e.t, w).Value
}

func (e *env) sessionOK(cookie string) bool {
	e.t.Helper()
	return e.do(req{method: "GET", path: "/api/admin/session", cookie: cookie}).Code == http.StatusOK
}

// ---------- /make: codes ----------

func TestCustomCodeUsedExactly(t *testing.T) {
	e := newEnv(t, envOpt{})
	for _, code := range []string{"Ab-_9", "x", "ABCDEFGH", "abcdefgh"} {
		l := e.mustMake("https://example.com/"+code, code)
		if l.Code != code {
			t.Fatalf("asked for %q, got %q", code, l.Code)
		}
		if l.ShortURL != "https://go.krish.codes/"+code {
			t.Fatalf("short URL %q", l.ShortURL)
		}
	}
}

func TestBlankCodeIsRandom(t *testing.T) {
	e := newEnv(t, envOpt{})
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		l := e.mustMake("https://example.com/", "")
		if len(l.Code) != rules.RandomCodeLen {
			t.Fatalf("random code %q has %d characters", l.Code, len(l.Code))
		}
		for _, c := range l.Code {
			if !strings.ContainsRune(rules.Alphabet, c) {
				t.Fatalf("random code %q is not base62", l.Code)
			}
		}
		seen[l.Code] = true
	}
	if len(seen) != 20 {
		t.Fatalf("%d distinct codes in 20", len(seen))
	}
}

func TestRejectedCodes(t *testing.T) {
	e := newEnv(t, envOpt{})
	orig := e.mustMake("https://original.example/", "taken")
	cases := map[string]string{
		"taken":     "code_taken",
		"make":      "code_reserved",
		"Admin":     "code_reserved",
		"API":       "code_reserved",
		"assets":    "code_reserved",
		"healthZ":   "code_reserved",
		"123456789": "invalid_code", // 9 characters
		"a b":       "invalid_code",
		"a.b":       "invalid_code",
		"a/b":       "invalid_code",
		"ünï":       "invalid_code",
		" taken":    "invalid_code",
	}
	for code, want := range cases {
		w, _ := e.make("https://new.example/", code)
		status := http.StatusBadRequest
		if want == "code_taken" {
			status = http.StatusConflict
		}
		wantErr(t, w, status, want)
	}
	// The taken code still points to the original URL; nothing was replaced or added.
	_, target, _ := e.store.Target(context.Background(), "taken")
	if target != "https://original.example/" {
		t.Fatalf("taken now points to %s", target)
	}
	links, total, _ := e.store.ListLinks(context.Background(), store.ListParams{Limit: 100})
	if total != 1 || links[0].ID != orig.ID {
		t.Fatalf("%d links exist, want only the original", total)
	}
}

func TestSimultaneousSameCode(t *testing.T) {
	e := newEnv(t, envOpt{})
	for round := 0; round < 10; round++ {
		code := "race" + string(rune('a'+round))
		const n = 8
		var wg sync.WaitGroup
		start := make(chan struct{})
		statuses := make([]int, n)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				w, _ := e.make("https://example.com/"+string(rune('0'+i)), code)
				statuses[i] = w.Code
			}()
		}
		close(start)
		wg.Wait()
		created := 0
		for _, s := range statuses {
			switch s {
			case http.StatusCreated:
				created++
			case http.StatusConflict:
			default:
				t.Fatalf("unexpected status %d", s)
			}
		}
		if created != 1 {
			t.Fatalf("round %d: %d requests got the code, want exactly 1", round, created)
		}
	}
}

// codeBytes returns 16 random-source bytes that RandomCode turns into code: one byte per
// character, then bytes it must reject.
func codeBytes(code string) []byte {
	b := make([]byte, 0, 16)
	for i := 0; i < len(code); i++ {
		b = append(b, byte(strings.IndexByte(rules.Alphabet, code[i])))
	}
	for len(b) < 16 {
		b = append(b, 255)
	}
	return b
}

func TestRandomCollisionRetries(t *testing.T) {
	var src []byte
	src = append(src, codeBytes("Exists1")...) // 1st try: taken
	src = append(src, codeBytes("healthz")...) // 2nd try: reserved
	src = append(src, codeBytes("HEALTHZ")...) // 3rd try: reserved, other case
	src = append(src, codeBytes("FreeOne")...) // 4th try: free
	e := newEnv(t, envOpt{random: io.MultiReader(bytes.NewReader(codeBytes("Exists1")), bytes.NewReader(src))})
	first := e.mustMake("https://first.example/", "")
	if first.Code != "Exists1" {
		t.Fatalf("setup: got %q", first.Code)
	}
	l := e.mustMake("https://second.example/", "")
	if l.Code != "FreeOne" {
		t.Fatalf("after collisions got %q, want FreeOne", l.Code)
	}
	_, target, _ := e.store.Target(context.Background(), "Exists1")
	if target != "https://first.example/" {
		t.Fatal("a collision overwrote the existing link")
	}
}

func TestRandomGivesUpAfterAttempts(t *testing.T) {
	var src []byte
	for i := 0; i < 1+randomAttempts; i++ {
		src = append(src, codeBytes("Same123")...)
	}
	e := newEnv(t, envOpt{random: bytes.NewReader(src)})
	e.mustMake("https://first.example/", "")
	w, _ := e.make("https://second.example/", "")
	wantErr(t, w, http.StatusInternalServerError, "code_generation_failed")
}

// ---------- /make: URLs ----------

func TestURLValidation(t *testing.T) {
	e := newEnv(t, envOpt{})
	bad := map[string]string{
		"javascript:alert(1)":               "invalid_url",
		"JAVASCRIPT:alert(document.cookie)": "invalid_url",
		"data:text/html,hi":                 "invalid_url",
		"ftp://example.com/":                "invalid_url",
		"example.com":                       "invalid_url",
		"/relative":                         "invalid_url",
		"":                                  "invalid_url",
		"https://go.krish.codes/abc":        "self_link",
		"https://GO.KRISH.CODES./x":         "self_link",
		"http://go.krish.codes:80/":         "self_link",
		"https://user:pass@example.com":     "invalid_url",
		"https://example.com/" + strings.Repeat("x", 2048): "invalid_url",
	}
	for u, code := range bad {
		w, _ := e.make(u, "")
		wantErr(t, w, http.StatusBadRequest, code)
	}
	l := e.mustMake("  https://example.com/a?b=c#d  ", "ok")
	if l.URL != "https://example.com/a?b=c#d" {
		t.Fatalf("stored %q", l.URL)
	}
}

// ---------- passwords ----------

func TestMakePasswordChecks(t *testing.T) {
	e := newEnv(t, envOpt{})
	body := func(pw string) map[string]string {
		return map[string]string{"url": "https://example.com", "code": "", "password": pw}
	}
	wantErr(t, e.do(req{method: "POST", path: "/api/make", body: body("wrong-password-1")}), 401, "wrong_password")
	wantErr(t, e.do(req{method: "POST", path: "/api/make", body: body("")}), 401, "password_required")
	wantErr(t, e.do(req{method: "POST", path: "/api/make", body: map[string]string{"url": "https://example.com"}}), 401, "password_required")
	wantErr(t, e.do(req{method: "POST", path: "/api/make", body: body(adminPW)}), 401, "wrong_password")
	if e.do(req{method: "POST", path: "/api/make", body: body(makePW)}).Code != http.StatusCreated {
		t.Fatal("right password refused")
	}
}

func TestUnsetPasswordsRefuse(t *testing.T) {
	e := newEnv(t, envOpt{noPWs: true})
	w := e.do(req{method: "POST", path: "/api/make", body: map[string]string{"url": "https://example.com", "password": "anything-at-all"}})
	wantErr(t, w, http.StatusServiceUnavailable, "password_not_set")
	wantErr(t, e.login("anything-at-all"), http.StatusServiceUnavailable, "password_not_set")
	// Setting only one leaves the other refused.
	e.pw.Set(context.Background(), auth.Make, makePW, nil)
	wantErr(t, e.login(makePW), http.StatusServiceUnavailable, "password_not_set")
}

func TestLoginChecks(t *testing.T) {
	e := newEnv(t, envOpt{})
	wantErr(t, e.login("wrong-password-1"), 401, "wrong_password")
	wantErr(t, e.login(""), 401, "password_required")
	w := e.login(adminPW)
	if w.Code != http.StatusOK {
		t.Fatalf("login: %d", w.Code)
	}
	c := sessionCookie(t, w)
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Fatalf("cookie flags: %+v", c)
	}
	if c.MaxAge != int(sessionTT.Seconds()) || c.Expires.IsZero() {
		t.Fatalf("cookie expiry: MaxAge=%d Expires=%v", c.MaxAge, c.Expires)
	}
	if len(c.Value) < 40 {
		t.Fatalf("token too short: %d", len(c.Value))
	}
	n, _ := e.store.CountSessions(context.Background())
	if n != 1 {
		t.Fatalf("%d sessions", n)
	}
}

func TestDevModeCookieIsNotSecure(t *testing.T) {
	e := newEnv(t, envOpt{dev: true})
	c := sessionCookie(t, e.login(adminPW))
	if c.Secure || c.Name != "sid" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("dev cookie: %+v", c)
	}
}

var adminEndpoints = []req{
	{method: "GET", path: "/api/admin/session"},
	{method: "GET", path: "/api/admin/links"},
	{method: "PATCH", path: "/api/admin/links/1", body: map[string]string{"url": "https://x.example"}},
	{method: "DELETE", path: "/api/admin/links/1"},
	{method: "PUT", path: "/api/admin/passwords/make", body: map[string]string{"new_password": "brand-new-password"}},
	{method: "PUT", path: "/api/admin/passwords/admin", body: map[string]string{"current_password": makePW, "new_password": "brand-new-password"}},
}

func TestMakePasswordCannotAccessAdmin(t *testing.T) {
	e := newEnv(t, envOpt{})
	l := e.mustMake("https://example.com", "keep")
	wantErr(t, e.login(makePW), 401, "wrong_password")
	for _, r := range adminEndpoints {
		// Without a session, nothing works, even with the make password as cookie or header.
		for _, cookie := range []string{"", makePW} {
			r.cookie = cookie
			r.header = map[string]string{"Authorization": "Bearer " + makePW}
			wantErr(t, e.do(r), 401, "unauthorized")
		}
	}
	if _, err := e.store.LinkByID(context.Background(), l.ID); err != nil {
		t.Fatal("the link was changed")
	}
	if err := e.pw.Verify(context.Background(), auth.Make, makePW); err != nil {
		t.Fatal("the make password was changed")
	}
}

func TestChangedMakePasswordAppliesAtOnce(t *testing.T) {
	e := newEnv(t, envOpt{})
	sid := e.mustLogin()
	const next = "next-make-password"
	w := e.do(req{method: "PUT", path: "/api/admin/passwords/make", cookie: sid, body: map[string]string{"new_password": next}})
	if w.Code != http.StatusNoContent {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	try := func(pw string) int {
		return e.do(req{method: "POST", path: "/api/make", body: map[string]string{"url": "https://example.com", "password": pw}}).Code
	}
	if try(makePW) != http.StatusUnauthorized {
		t.Fatal("the old make password still works")
	}
	if try(next) != http.StatusCreated {
		t.Fatal("the new make password does not work")
	}
	// Changed from outside (the set-password command), the running server sees it at once too.
	if err := e.pw.Set(context.Background(), auth.Make, "third-make-password", nil); err != nil {
		t.Fatal(err)
	}
	if try(next) != http.StatusUnauthorized || try("third-make-password") != http.StatusCreated {
		t.Fatal("a change made outside the server did not apply at once")
	}
}

func TestSetPasswordRules(t *testing.T) {
	e := newEnv(t, envOpt{})
	sid := e.mustLogin()
	put := func(path string, body map[string]string) *httptest.ResponseRecorder {
		return e.do(req{method: "PUT", path: path, cookie: sid, body: body})
	}
	wantErr(t, put("/api/admin/passwords/make", map[string]string{"new_password": "short"}), 400, "invalid_password_length")
	wantErr(t, put("/api/admin/passwords/make", map[string]string{"new_password": strings.Repeat("x", 73)}), 400, "invalid_password_length")
	wantErr(t, put("/api/admin/passwords/make", map[string]string{"new_password": adminPW}), 400, "passwords_must_differ")
	wantErr(t, put("/api/admin/passwords/admin", map[string]string{"current_password": "wrong-password-1", "new_password": "valid-new-password"}), 403, "wrong_password")
	wantErr(t, put("/api/admin/passwords/admin", map[string]string{"new_password": "valid-new-password"}), 400, "password_required")
	wantErr(t, put("/api/admin/passwords/admin", map[string]string{"current_password": adminPW, "new_password": makePW}), 400, "passwords_must_differ")
	wantErr(t, put("/api/admin/passwords/admin", map[string]string{"current_password": adminPW, "new_password": "short"}), 400, "invalid_password_length")
	if !e.sessionOK(sid) {
		t.Fatal("a refused change ended the session")
	}
}

// ---------- sessions ----------

func TestSessionExpiry(t *testing.T) {
	e := newEnv(t, envOpt{})
	sid := e.mustLogin()
	e.clock.Advance(sessionTT - time.Minute)
	if !e.sessionOK(sid) {
		t.Fatal("session ended early")
	}
	e.clock.Advance(2 * time.Minute)
	w := e.do(req{method: "GET", path: "/api/admin/session", cookie: sid})
	wantErr(t, w, 401, "unauthorized")
	if c := sessionCookie(t, w); c.MaxAge >= 0 {
		t.Fatal("an expired session's cookie was not cleared")
	}
}

func TestLogout(t *testing.T) {
	e := newEnv(t, envOpt{})
	sid := e.mustLogin()
	other := e.mustLogin()
	w := e.do(req{method: "POST", path: "/api/admin/logout", cookie: sid})
	if w.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", w.Code)
	}
	if c := sessionCookie(t, w); c.MaxAge >= 0 {
		t.Fatal("logout did not clear the cookie")
	}
	if e.sessionOK(sid) {
		t.Fatal("the session still works after logout")
	}
	if !e.sessionOK(other) {
		t.Fatal("logout ended a different session")
	}
}

func TestAdminPasswordChangeSignsOutOthers(t *testing.T) {
	e := newEnv(t, envOpt{})
	mine := e.mustLogin()
	other1 := e.mustLogin()
	other2 := e.mustLogin()
	const next = "next-admin-password"
	w := e.do(req{method: "PUT", path: "/api/admin/passwords/admin", cookie: mine,
		body: map[string]string{"current_password": adminPW, "new_password": next}})
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	fresh := sessionCookie(t, w).Value
	if e.sessionOK(other1) || e.sessionOK(other2) {
		t.Fatal("another session survived the admin password change")
	}
	if e.sessionOK(mine) {
		t.Fatal("the old token of this browser still works")
	}
	if !e.sessionOK(fresh) {
		t.Fatal("this browser was signed out")
	}
	wantErr(t, e.login(adminPW), 401, "wrong_password")
	if e.login(next).Code != http.StatusOK {
		t.Fatal("the new admin password does not work")
	}
}

func TestAdminResetFromServerEndsAllSessions(t *testing.T) {
	e := newEnv(t, envOpt{})
	a, b := e.mustLogin(), e.mustLogin()
	// What "shortener set-password admin" does, while the server runs.
	if err := e.pw.Set(context.Background(), auth.Admin, "reset-admin-password", nil); err != nil {
		t.Fatal(err)
	}
	if e.sessionOK(a) || e.sessionOK(b) {
		t.Fatal("a session survived the reset")
	}
	if e.login("reset-admin-password").Code != http.StatusOK {
		t.Fatal("the reset password does not work")
	}
}

// ---------- links ----------

func TestEditCodeKeepsClicks(t *testing.T) {
	e := newEnv(t, envOpt{})
	sid := e.mustLogin()
	l := e.mustMake("https://example.com/target", "old")
	for i := 0; i < 3; i++ {
		w := e.do(req{method: "GET", path: "/old", header: map[string]string{"Referer": "https://News.Example.org/some/path?x=1"}})
		if w.Code != http.StatusFound {
			t.Fatalf("redirect: %d", w.Code)
		}
	}
	e.rec.Close(context.Background()) // write the queued clicks
	w := e.do(req{method: "PATCH", path: "/api/admin/links/" + itoa(l.ID), cookie: sid, body: map[string]string{"code": "new"}})
	if w.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", w.Code, w.Body.String())
	}
	var lr linkResp
	json.Unmarshal(w.Body.Bytes(), &lr)
	if lr.Link.Code != "new" || lr.Link.ClickCount != 3 || lr.Link.ID != l.ID {
		t.Fatalf("after edit: %+v", lr.Link)
	}
	if n, _ := e.store.CountClicks(context.Background(), l.ID); n != 3 {
		t.Fatalf("%d click rows, want 3", n)
	}
	if w := e.do(req{method: "GET", path: "/old"}); w.Code != http.StatusNotFound {
		t.Fatalf("old code: %d, want 404", w.Code)
	}
	if w := e.do(req{method: "GET", path: "/new"}); w.Code != http.StatusFound || w.Header().Get("Location") != "https://example.com/target" {
		t.Fatalf("new code: %d %s", w.Code, w.Header().Get("Location"))
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestEditValidation(t *testing.T) {
	e := newEnv(t, envOpt{})
	sid := e.mustLogin()
	a := e.mustMake("https://a.example", "a")
	e.mustMake("https://b.example", "b")
	patch := func(id int64, body any) *httptest.ResponseRecorder {
		return e.do(req{method: "PATCH", path: "/api/admin/links/" + itoa(id), cookie: sid, body: body})
	}
	wantErr(t, patch(a.ID, map[string]string{"code": "b"}), 409, "code_taken")
	wantErr(t, patch(a.ID, map[string]string{"code": "Admin"}), 400, "code_reserved")
	wantErr(t, patch(a.ID, map[string]string{"code": "123456789"}), 400, "invalid_code")
	wantErr(t, patch(a.ID, map[string]string{"code": ""}), 400, "invalid_code")
	wantErr(t, patch(a.ID, map[string]string{"url": "javascript:alert(1)"}), 400, "invalid_url")
	wantErr(t, patch(a.ID, map[string]string{"url": "https://go.krish.codes/b"}), 400, "self_link")
	wantErr(t, patch(a.ID, map[string]string{}), 400, "invalid_request")
	wantErr(t, patch(a.ID, map[string]any{"code": "x", "extra": 1}), 400, "invalid_json")
	wantErr(t, patch(9999, map[string]string{"code": "zz"}), 404, "not_found")
	wantErr(t, e.do(req{method: "PATCH", path: "/api/admin/links/abc", cookie: sid, body: map[string]string{"code": "zz"}}), 404, "not_found")
	w := patch(a.ID, map[string]string{"url": "https://a2.example/"})
	if w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	var lr linkResp
	json.Unmarshal(w.Body.Bytes(), &lr)
	if lr.Link.Code != "a" || lr.Link.URL != "https://a2.example/" {
		t.Fatalf("%+v", lr.Link)
	}
}

func TestDeleteLink(t *testing.T) {
	e := newEnv(t, envOpt{})
	sid := e.mustLogin()
	l := e.mustMake("https://example.com", "del")
	e.do(req{method: "GET", path: "/del"})
	e.rec.Close(context.Background())
	if w := e.do(req{method: "DELETE", path: "/api/admin/links/" + itoa(l.ID), cookie: sid}); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", w.Code)
	}
	if n, _ := e.store.CountClicks(context.Background(), l.ID); n != 0 {
		t.Fatal("clicks survived the delete")
	}
	if w := e.do(req{method: "GET", path: "/del"}); w.Code != http.StatusNotFound {
		t.Fatal("the deleted code still redirects")
	}
	wantErr(t, e.do(req{method: "DELETE", path: "/api/admin/links/" + itoa(l.ID), cookie: sid}), 404, "not_found")
	e.mustMake("https://other.example", "del") // the code is free again
}

func TestListLinksAPI(t *testing.T) {
	e := newEnv(t, envOpt{})
	sid := e.mustLogin()
	for _, c := range []string{"one", "two", "three", "four", "five"} {
		e.clock.Advance(time.Second)
		e.mustMake("https://"+c+".example/", c)
	}
	get := func(q string) (int, []string, int) {
		w := e.do(req{method: "GET", path: "/api/admin/links" + q, cookie: sid})
		var v struct {
			Links []linkJSON
			Total int
		}
		json.Unmarshal(w.Body.Bytes(), &v)
		var codes []string
		for _, l := range v.Links {
			codes = append(codes, l.Code)
		}
		return w.Code, codes, v.Total
	}
	if _, codes, total := get(""); total != 5 || strings.Join(codes, ",") != "five,four,three,two,one" {
		t.Fatalf("default: %v %d", codes, total)
	}
	if _, codes, _ := get("?sort=code&order=asc&per_page=2&page=2"); strings.Join(codes, ",") != "one,three" {
		t.Fatalf("page 2: %v", codes)
	}
	if _, codes, total := get("?q=F"); total != 2 || strings.Join(codes, ",") != "five,four" {
		t.Fatalf("search: %v %d", codes, total)
	}
	for _, bad := range []string{"?sort=id", "?order=up", "?page=0", "?per_page=101", "?page=x"} {
		if status, _, _ := get(bad); status != 400 {
			t.Fatalf("%s: %d", bad, status)
		}
	}
	w := e.do(req{method: "GET", path: "/api/admin/links?per_page=1", cookie: sid})
	if !strings.Contains(w.Body.String(), `"created_at":"2026-12-25T10:00:05.000Z"`) {
		t.Fatalf("times are not UTC ISO: %s", w.Body.String())
	}
}

// ---------- redirects and pages ----------

func TestRedirect(t *testing.T) {
	e := newEnv(t, envOpt{})
	e.mustMake("https://example.com/path?x=1", "go")
	w := e.do(req{method: "GET", path: "/go"})
	if w.Code != http.StatusFound || w.Header().Get("Location") != "https://example.com/path?x=1" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("redirect may be cached")
	}
	for _, p := range []string{"/GO", "/nope", "/go/", "/go/x", "/a.b", "/123456789", "/favicon.ico"} {
		w := e.do(req{method: "GET", path: p})
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Link not found") {
			t.Fatalf("%s: %d", p, w.Code)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: 404 may be cached", p)
		}
	}
	// HEAD redirects but is not counted; GET is counted with the referrer host only.
	e.do(req{method: "HEAD", path: "/go"})
	e.do(req{method: "GET", path: "/go", header: map[string]string{"Referer": "https://Social.Example.com/post/1?secret=x"}})
	e.rec.Close(context.Background())
	l, _, _ := e.store.ListLinks(context.Background(), store.ListParams{Limit: 1})
	if l[0].ClickCount != 2 { // the first GET above + this one
		t.Fatalf("click_count = %d, want 2", l[0].ClickCount)
	}
}

func TestRootAndPages(t *testing.T) {
	e := newEnv(t, envOpt{})
	if w := e.do(req{method: "GET", path: "/"}); w.Code != http.StatusFound || w.Header().Get("Location") != "/make" {
		t.Fatalf("/: %d %s", w.Code, w.Header().Get("Location"))
	}
	for _, p := range []string{"/make", "/admin"} {
		w := e.do(req{method: "GET", path: p})
		if w.Code != 200 || !strings.Contains(w.Body.String(), "<title>app</title>") {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	w := e.do(req{method: "GET", path: "/assets/app-1234.js"})
	if w.Code != 200 || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("asset: %d %s", w.Code, w.Header().Get("Cache-Control"))
	}
	for _, p := range []string{"/assets/", "/assets/missing.js"} {
		if w := e.do(req{method: "GET", path: p}); w.Code != http.StatusNotFound {
			t.Fatalf("%s: %d", p, w.Code)
		}
	}
	// The router cleans ".." away with a redirect; the file is never served from /assets/.
	if w := e.do(req{method: "GET", path: "/assets/../index.html"}); w.Code == http.StatusOK {
		t.Fatal("path traversal served a file")
	}
	w = e.do(req{method: "GET", path: "/healthz"})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"ok"`) {
		t.Fatalf("healthz: %d %s", w.Code, w.Body.String())
	}
	wantErr(t, e.do(req{method: "GET", path: "/api/nothing"}), 404, "not_found")
}

func TestSecurityHeaders(t *testing.T) {
	e := newEnv(t, envOpt{})
	for _, p := range []string{"/make", "/api/admin/session", "/nope"} {
		h := e.do(req{method: "GET", path: p}).Header()
		if !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'self'") ||
			!strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
			h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("X-Frame-Options") != "DENY" ||
			h.Get("Strict-Transport-Security") == "" ||
			h.Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("%s: missing security headers: %v", p, h)
		}
	}
}

func TestOriginCheck(t *testing.T) {
	e := newEnv(t, envOpt{})
	sid := e.mustLogin()
	for _, o := range []string{"", "https://evil.example", "http://go.krish.codes", "null", "https://go.krish.codes.evil.example"} {
		o := o
		w := e.do(req{method: "POST", path: "/api/make", origin: &o, body: map[string]string{"url": "https://example.com", "password": makePW}})
		wantErr(t, w, 403, "bad_origin")
		w = e.do(req{method: "POST", path: "/api/admin/logout", cookie: sid, origin: &o})
		wantErr(t, w, 403, "bad_origin")
		w = e.do(req{method: "DELETE", path: "/api/admin/links/1", cookie: sid, origin: &o})
		wantErr(t, w, 403, "bad_origin")
	}
	if !e.sessionOK(sid) {
		t.Fatal("a cross-origin logout worked")
	}
	// Dev origins are refused outside dev mode.
	dev := "http://localhost:5173"
	wantErr(t, e.do(req{method: "POST", path: "/api/admin/login", origin: &dev, body: map[string]string{"password": adminPW}}), 403, "bad_origin")
	d := newEnv(t, envOpt{dev: true})
	if w := d.do(req{method: "POST", path: "/api/admin/login", origin: &dev, body: map[string]string{"password": adminPW}}); w.Code != 200 {
		t.Fatalf("dev origin in dev mode: %d", w.Code)
	}
}

func TestBodyLimitsAndJSON(t *testing.T) {
	e := newEnv(t, envOpt{})
	big := `{"url":"https://example.com/` + strings.Repeat("a", 20000) + `","password":"x"}`
	wantErr(t, e.do(req{method: "POST", path: "/api/make", body: big}), 413, "body_too_large")
	wantErr(t, e.do(req{method: "POST", path: "/api/make", body: "{not json"}), 400, "invalid_json")
	wantErr(t, e.do(req{method: "POST", path: "/api/make", body: `{"url":"https://a.example","password":"x"} {}`}), 400, "invalid_json")
	wantErr(t, e.do(req{method: "POST", path: "/api/make", body: `{"url":"https://a.example","pass":"x"}`}), 400, "invalid_json")
	w := e.do(req{method: "POST", path: "/api/make", body: `{"url":"https://a.example"}`, header: map[string]string{"Content-Type": "text/plain"}})
	wantErr(t, w, 415, "invalid_json")
}

func TestPasswordsNeverInResponses(t *testing.T) {
	e := newEnv(t, envOpt{})
	sid := e.mustLogin()
	e.mustMake("https://example.com", "abc")
	for _, r := range []req{
		{method: "GET", path: "/api/admin/links", cookie: sid},
		{method: "GET", path: "/api/admin/session", cookie: sid},
	} {
		body := e.do(r).Body.String()
		if strings.Contains(body, makePW) || strings.Contains(body, adminPW) || strings.Contains(body, "$2a$") {
			t.Fatalf("%s leaks a password or hash: %s", r.path, body)
		}
	}
}

func TestBcryptBusy(t *testing.T) {
	e := newEnv(t, envOpt{})
	// Replace the hasher with one that allows nothing to wait, and keep its only slot busy.
	h := auth.NewHasher(bcrypt.MinCost, 1, 0, time.Millisecond)
	e.pw.Hasher = h
	slow := make(chan struct{})
	go func() {
		// Hash a long run of work while the request below arrives.
		for {
			select {
			case <-slow:
				return
			default:
				h.Hash(context.Background(), "keep-the-slot-busy")
			}
		}
	}()
	defer close(slow)
	busy := 0
	for i := 0; i < 50; i++ {
		if w := e.login(adminPW); w.Code == http.StatusTooManyRequests {
			if errCode(t, w) != "too_busy" || w.Header().Get("Retry-After") == "" {
				t.Fatal("bad busy answer")
			}
			busy++
		}
	}
	if busy == 0 {
		t.Fatal("never refused while busy")
	}
}
