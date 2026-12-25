package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"shortener/internal/auth"
	"shortener/internal/db"
	"shortener/internal/rules"
	"shortener/internal/store"
)

const (
	randomAttempts = 5
	defaultPerPage = 25
	maxPerPage     = 100
)

type linkJSON struct {
	ID         int64  `json:"id"`
	Code       string `json:"code"`
	URL        string `json:"url"`
	ShortURL   string `json:"short_url"`
	ClickCount int64  `json:"click_count"`
	CreatedAt  string `json:"created_at"` // UTC; the browser shows it in local time
	UpdatedAt  string `json:"updated_at"`
}

func (s *Server) shortURL(code string) string {
	return strings.TrimRight(s.cfg.PublicURL.String(), "/") + "/" + code
}

func (s *Server) toJSON(l store.Link) linkJSON {
	return linkJSON{
		ID: l.ID, Code: l.Code, URL: l.URL, ShortURL: s.shortURL(l.Code), ClickCount: l.ClickCount,
		CreatedAt: db.FormatTime(l.CreatedAt), UpdatedAt: db.FormatTime(l.UpdatedAt),
	}
}

func (s *Server) internalError(w http.ResponseWriter, what string, err error) {
	s.log.Error(what, "err", err)
	writeError(w, http.StatusInternalServerError, "internal", "Something went wrong on the server.")
}

// passwordError answers a failed password check. It returns true if err was handled.
func (s *Server) passwordError(w http.ResponseWriter, err error, which string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, auth.ErrNotSet):
		writeError(w, http.StatusServiceUnavailable, "password_not_set",
			"The "+which+" password has not been set. Set it on the server with: shortener set-password "+which)
	case errors.Is(err, auth.ErrWrong):
		writeError(w, http.StatusUnauthorized, "wrong_password", "Wrong password.")
	case errors.Is(err, auth.ErrBusy):
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "too_busy", "Too many password checks at once. Try again in a few seconds.")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusServiceUnavailable, "too_busy", "The request was cancelled.")
	default:
		s.internalError(w, "password check", err)
	}
	return true
}

// validationError answers a code or URL rule failure. It returns true if err was handled.
func validationError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, rules.ErrCodeReserved):
		writeError(w, http.StatusBadRequest, "code_reserved", "This code is reserved. Choose another one.")
	case errors.Is(err, rules.ErrCodeInvalid):
		writeError(w, http.StatusBadRequest, "invalid_code", "The code must be 1-8 characters: letters, digits, - and _.")
	case errors.Is(err, rules.ErrSelfLink):
		writeError(w, http.StatusBadRequest, "self_link", "Links to this shortener are not allowed, because they would loop.")
	case errors.Is(err, rules.ErrURLTooLong):
		writeError(w, http.StatusBadRequest, "invalid_url", "The URL is too long (at most 2048 characters).")
	case errors.Is(err, rules.ErrURLUserInfo), errors.Is(err, rules.ErrURLHostASCII):
		writeError(w, http.StatusBadRequest, "invalid_url", capitalize(err.Error())+".")
	default:
		writeError(w, http.StatusBadRequest, "invalid_url", "Enter an absolute URL that starts with http:// or https://.")
	}
	return true
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func codeTaken(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, "code_taken", "This code is already taken. Choose another one.")
}

// POST /api/make  {"url": "...", "code": "" | "custom", "password": "..."}
func (s *Server) handleMake(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL      string `json:"url"`
		Code     string `json:"code"`
		Password string `json:"password"`
	}
	if !decode(w, r, &req) {
		return
	}
	// Pure checks first: they cost nothing and reveal nothing about stored links.
	target, err := rules.CheckURL(req.URL, s.selfHost)
	if validationError(w, err) {
		return
	}
	if req.Code != "" && validationError(w, rules.CheckCode(req.Code)) {
		return
	}
	if req.Password == "" {
		writeError(w, http.StatusUnauthorized, "password_required", "Enter the make password.")
		return
	}
	if s.passwordError(w, s.passwords.Verify(r.Context(), auth.Make, req.Password), "make") {
		return
	}

	if req.Code != "" {
		// A custom code is used exactly as entered or not at all; an existing link is never replaced.
		l, err := s.store.CreateLink(r.Context(), req.Code, target)
		switch {
		case errors.Is(err, store.ErrCodeTaken):
			codeTaken(w)
		case err != nil:
			s.internalError(w, "create link", err)
		default:
			writeJSON(w, http.StatusCreated, map[string]linkJSON{"link": s.toJSON(l)})
		}
		return
	}

	for attempt := 0; attempt < randomAttempts; attempt++ {
		code, err := rules.RandomCode(s.random)
		if err != nil {
			s.internalError(w, "random code", err)
			return
		}
		if rules.IsReserved(code) {
			continue
		}
		l, err := s.store.CreateLink(r.Context(), code, target)
		if errors.Is(err, store.ErrCodeTaken) {
			continue // collision: try another code
		}
		if err != nil {
			s.internalError(w, "create link", err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]linkJSON{"link": s.toJSON(l)})
		return
	}
	s.log.Error("could not find a free random code", "attempts", randomAttempts)
	writeError(w, http.StatusInternalServerError, "code_generation_failed", "Could not find a free random code. Try again.")
}

// GET /{code}
func (s *Server) handleRedirect(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	if rules.CheckCode(code) != nil {
		s.notFound(w)
		return
	}
	id, target, err := s.store.Target(r.Context(), code)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w)
		return
	}
	if err != nil {
		s.log.Error("redirect lookup", "err", err)
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Del("Referrer-Policy") // let the browser's default policy decide what the destination sees
	h.Set("Cache-Control", "no-store")
	h.Set("Location", target)
	w.WriteHeader(http.StatusFound)
	if r.Method == http.MethodGet {
		s.clicks.Record(store.Click{LinkID: id, At: s.now(), ReferrerHost: referrerHost(r)})
	}
}

func referrerHost(r *http.Request) string {
	ref := r.Header.Get("Referer")
	if ref == "" || len(ref) > 4096 {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	h := rules.NormalizeHost(u.Hostname())
	if len(h) > 253 {
		return ""
	}
	return h
}

// --- sessions ---

func (s *Server) setSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(expires.Sub(s.now()).Seconds()),
		HttpOnly: true,
		Secure:   !s.cfg.Dev,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: !s.cfg.Dev, SameSite: http.SameSiteStrictMode,
	})
}

type sessionKey struct{}

type session struct {
	tokenHash []byte
	expires   time.Time
}

// requireSession lets the request through only with a valid admin session cookie.
func (s *Server) requireSession(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(s.cookieName)
		if err != nil || c.Value == "" || len(c.Value) > 100 {
			writeError(w, http.StatusUnauthorized, "unauthorized", "Sign in as admin first.")
			return
		}
		hash := auth.HashToken(c.Value)
		exp, err := s.store.SessionExpiry(r.Context(), hash)
		if errors.Is(err, store.ErrNotFound) {
			s.clearSessionCookie(w)
			writeError(w, http.StatusUnauthorized, "unauthorized", "Your session has ended. Sign in again.")
			return
		}
		if err != nil {
			s.internalError(w, "session lookup", err)
			return
		}
		ctx := context.WithValue(r.Context(), sessionKey{}, session{tokenHash: hash, expires: exp})
		next(w, r.WithContext(ctx))
	})
}

func (s *Server) newSession() (token string, ns *store.NewSession, err error) {
	token, hash, err := auth.NewToken()
	if err != nil {
		return "", nil, err
	}
	return token, &store.NewSession{TokenHash: hash, ExpiresAt: s.now().Add(s.cfg.SessionTTL)}, nil
}

// POST /api/admin/login  {"password": "..."}
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Password == "" {
		writeError(w, http.StatusUnauthorized, "password_required", "Enter the admin password.")
		return
	}
	if s.passwordError(w, s.passwords.Verify(r.Context(), auth.Admin, req.Password), "admin") {
		return
	}
	token, ns, err := s.newSession()
	if err != nil {
		s.internalError(w, "new session", err)
		return
	}
	if err := s.store.CreateSession(r.Context(), ns.TokenHash, ns.ExpiresAt); err != nil {
		s.internalError(w, "create session", err)
		return
	}
	s.setSessionCookie(w, token, ns.ExpiresAt)
	writeJSON(w, http.StatusOK, map[string]string{"expires_at": db.FormatTime(ns.ExpiresAt)})
}

// POST /api/admin/logout
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(s.cookieName); err == nil && c.Value != "" && len(c.Value) <= 100 {
		if err := s.store.DeleteSession(r.Context(), auth.HashToken(c.Value)); err != nil {
			s.internalError(w, "delete session", err)
			return
		}
	}
	s.clearSessionCookie(w)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/admin/session
func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	sess := r.Context().Value(sessionKey{}).(session)
	writeJSON(w, http.StatusOK, map[string]any{
		"expires_at": db.FormatTime(sess.expires),
		"clicks":     s.clicks.Stats(),
	})
}

// --- links ---

// GET /api/admin/links?q=&sort=&order=&page=&per_page=
func (s *Server) handleListLinks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sort := q.Get("sort")
	if sort == "" {
		sort = "created_at"
	}
	if !store.ValidSort(sort) {
		writeError(w, http.StatusBadRequest, "invalid_request", "sort must be code, url, created_at, updated_at or clicks.")
		return
	}
	order := q.Get("order")
	if order == "" {
		order = "desc"
	}
	if order != "asc" && order != "desc" {
		writeError(w, http.StatusBadRequest, "invalid_request", "order must be asc or desc.")
		return
	}
	page, perPage := 1, defaultPerPage
	if v := q.Get("page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1_000_000 {
			writeError(w, http.StatusBadRequest, "invalid_request", "page must be a positive number.")
			return
		}
		page = n
	}
	if v := q.Get("per_page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPerPage {
			writeError(w, http.StatusBadRequest, "invalid_request", "per_page must be between 1 and 100.")
			return
		}
		perPage = n
	}
	search := q.Get("q")
	if len(search) > rules.MaxURLLen {
		writeError(w, http.StatusBadRequest, "invalid_request", "The search text is too long.")
		return
	}
	links, total, err := s.store.ListLinks(r.Context(), store.ListParams{
		Query: search, Sort: sort, Desc: order == "desc", Limit: perPage, Offset: (page - 1) * perPage,
	})
	if err != nil {
		s.internalError(w, "list links", err)
		return
	}
	out := make([]linkJSON, len(links))
	for i, l := range links {
		out[i] = s.toJSON(l)
	}
	writeJSON(w, http.StatusOK, map[string]any{"links": out, "total": total, "page": page, "per_page": perPage})
}

func linkID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusNotFound, "not_found", "There is no such link.")
		return 0, false
	}
	return id, true
}

// PATCH /api/admin/links/{id}  {"code"?: "...", "url"?: "..."}
func (s *Server) handleUpdateLink(w http.ResponseWriter, r *http.Request) {
	id, ok := linkID(w, r)
	if !ok {
		return
	}
	var req struct {
		Code *string `json:"code"`
		URL  *string `json:"url"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Code == nil && req.URL == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Send a new code, a new URL or both.")
		return
	}
	if req.Code != nil && validationError(w, rules.CheckCode(*req.Code)) {
		return
	}
	if req.URL != nil {
		target, err := rules.CheckURL(*req.URL, s.selfHost)
		if validationError(w, err) {
			return
		}
		req.URL = &target
	}
	l, err := s.store.UpdateLink(r.Context(), id, req.Code, req.URL)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "There is no such link. It may have been deleted.")
	case errors.Is(err, store.ErrCodeTaken):
		codeTaken(w)
	case err != nil:
		s.internalError(w, "update link", err)
	default:
		writeJSON(w, http.StatusOK, map[string]linkJSON{"link": s.toJSON(l)})
	}
}

// DELETE /api/admin/links/{id}
func (s *Server) handleDeleteLink(w http.ResponseWriter, r *http.Request) {
	id, ok := linkID(w, r)
	if !ok {
		return
	}
	err := s.store.DeleteLink(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "There is no such link. It may already be deleted.")
	case err != nil:
		s.internalError(w, "delete link", err)
	default:
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}

// --- passwords ---

func (s *Server) setPasswordError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, auth.ErrPasswordLength):
		writeError(w, http.StatusBadRequest, "invalid_password_length",
			"The new password must be 12 to 72 bytes long (most characters are 1 byte, some are 2-4).")
	case errors.Is(err, auth.ErrSameAsOther):
		writeError(w, http.StatusBadRequest, "passwords_must_differ", "The make and admin passwords must be different.")
	default:
		return s.passwordError(w, err, "")
	}
	return true
}

// PUT /api/admin/passwords/make  {"new_password": "..."}
func (s *Server) handleSetMakePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		NewPassword string `json:"new_password"`
	}
	if !decode(w, r, &req) {
		return
	}
	if s.setPasswordError(w, s.passwords.Set(r.Context(), auth.Make, req.NewPassword, nil)) {
		return
	}
	s.log.Info("make password changed from /admin")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// PUT /api/admin/passwords/admin  {"current_password": "...", "new_password": "..."}
// Every other session ends; this browser gets a new session.
func (s *Server) handleSetAdminPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.CurrentPassword == "" {
		writeError(w, http.StatusBadRequest, "password_required", "Enter the current admin password.")
		return
	}
	if err := auth.CheckLength(req.NewPassword); s.setPasswordError(w, err) {
		return
	}
	if err := s.passwords.Verify(r.Context(), auth.Admin, req.CurrentPassword); err != nil {
		if errors.Is(err, auth.ErrWrong) {
			// 403, not 401: the session is fine, only the current password is wrong.
			writeError(w, http.StatusForbidden, "wrong_password", "The current admin password is wrong.")
			return
		}
		s.passwordError(w, err, "admin")
		return
	}
	token, ns, err := s.newSession()
	if err != nil {
		s.internalError(w, "new session", err)
		return
	}
	if s.setPasswordError(w, s.passwords.Set(r.Context(), auth.Admin, req.NewPassword, ns)) {
		return
	}
	s.log.Info("admin password changed from /admin; other sessions ended")
	s.setSessionCookie(w, token, ns.ExpiresAt)
	writeJSON(w, http.StatusOK, map[string]string{"expires_at": db.FormatTime(ns.ExpiresAt)})
}

// --- health ---

// GET /healthz
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		s.log.Error("health check", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "database unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
