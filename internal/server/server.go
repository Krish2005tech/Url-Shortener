// Package server is the HTTP side: the redirect, the JSON API and the embedded React pages.
package server

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"shortener/internal/auth"
	"shortener/internal/clicks"
	"shortener/internal/store"
)

// Config is what the server needs to know about where it runs.
type Config struct {
	// PublicURL is the address people use, e.g. https://go.krish.codes. Short URLs are built from
	// it, links to its host are refused, and its origin is the only one allowed to change data.
	PublicURL *url.URL
	// Dev allows a non-Secure cookie (for http://localhost) and the extra origins below.
	Dev bool
	// ExtraOrigins are also allowed to change data; only used in dev mode (e.g. the Vite server).
	ExtraOrigins []string
	SessionTTL   time.Duration
}

// Server handles every request.
type Server struct {
	cfg       Config
	store     *store.Store
	passwords *auth.Passwords
	clicks    *clicks.Recorder
	log       *slog.Logger
	now       func() time.Time
	random    io.Reader // crypto/rand.Reader, replaceable in tests

	origins    map[string]bool
	selfHost   string
	cookieName string
	index      []byte // the built index.html
	static     fs.FS
}

// Options holds the dependencies of New.
type Options struct {
	Config    Config
	Store     *store.Store
	Passwords *auth.Passwords
	Clicks    *clicks.Recorder
	Log       *slog.Logger
	Static    fs.FS            // the built frontend: index.html and assets/
	Now       func() time.Time // nil for time.Now
	Random    io.Reader        // nil for crypto/rand.Reader
}

// New builds a Server. It fails if the frontend has no index.html.
func New(o Options) (*Server, error) {
	if o.Config.PublicURL == nil || o.Config.PublicURL.Host == "" {
		return nil, errors.New("server: PublicURL is required")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Random == nil {
		o.Random = rand.Reader
	}
	index, err := fs.ReadFile(o.Static, "index.html")
	if err != nil {
		return nil, errors.New("server: the frontend is missing index.html (run npm run build in web/)")
	}
	s := &Server{
		cfg:       o.Config,
		store:     o.Store,
		passwords: o.Passwords,
		clicks:    o.Clicks,
		log:       o.Log,
		now:       o.Now,
		random:    o.Random,
		origins:   map[string]bool{origin(o.Config.PublicURL): true},
		selfHost:  o.Config.PublicURL.Hostname(),
		index:     index,
		static:    o.Static,
	}
	if o.Config.Dev {
		s.cookieName = "sid"
		for _, x := range o.Config.ExtraOrigins {
			s.origins[strings.TrimRight(x, "/")] = true
		}
	} else {
		// __Host- makes browsers insist on Secure, Path=/ and no Domain attribute.
		s.cookieName = "__Host-sid"
	}
	return s, nil
}

func origin(u *url.URL) string { return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) }

// Handler returns the full handler with all middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/make", http.StatusFound)
	})
	mux.HandleFunc("GET /make", s.handleIndex)
	mux.HandleFunc("GET /admin", s.handleIndex)
	mux.HandleFunc("GET /assets/", s.handleAsset)
	mux.HandleFunc("GET /healthz", s.handleHealth)

	mux.HandleFunc("POST /api/make", s.handleMake)
	mux.HandleFunc("POST /api/admin/login", s.handleLogin)
	mux.HandleFunc("POST /api/admin/logout", s.handleLogout)
	mux.Handle("GET /api/admin/session", s.requireSession(s.handleSession))
	mux.Handle("GET /api/admin/links", s.requireSession(s.handleListLinks))
	mux.Handle("PATCH /api/admin/links/{id}", s.requireSession(s.handleUpdateLink))
	mux.Handle("DELETE /api/admin/links/{id}", s.requireSession(s.handleDeleteLink))
	mux.Handle("PUT /api/admin/passwords/make", s.requireSession(s.handleSetMakePassword))
	mux.Handle("PUT /api/admin/passwords/admin", s.requireSession(s.handleSetAdminPassword))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "There is no such API endpoint.")
	})

	mux.HandleFunc("GET /{code}", s.handleRedirect)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { s.notFound(w) })

	return s.recoverer(s.logRequests(s.securityHeaders(s.checkOrigin(mux))))
}

// cleanSessions removes expired sessions every interval until ctx ends.
func (s *Server) CleanSessions(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := s.store.DeleteExpiredSessions(ctx); err != nil && ctx.Err() == nil {
				s.log.Error("cleaning sessions", "err", err)
			} else if n > 0 {
				s.log.Info("removed expired sessions", "count", n)
			}
		}
	}
}
