package server

import (
	"io/fs"
	"net/http"
	"strings"
)

// handleIndex serves the React app for /make and /admin. The page itself must not be cached for
// long, because it names the current hashed asset files.
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	w.Write(s.index)
}

// handleAsset serves Vite's hashed files from /assets/. Their names change with their content, so
// they can be cached forever. Directory listings are never shown.
func (s *Server) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/")
	if strings.HasSuffix(name, "/") || !fs.ValidPath(name) {
		s.notFound(w)
		return
	}
	if st, err := fs.Stat(s.static, name); err != nil || st.IsDir() {
		s.notFound(w)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeFileFS(w, r, s.static, name)
}

const notFoundPage = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>Link not found</title>
</head>
<body>
<main>
<h1>Link not found</h1>
<p>There is no short link at this address. Check that it was typed exactly: codes are case-sensitive.</p>
</main>
</body>
</html>
`

func (s *Server) notFound(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store") // the code may be created later
	w.WriteHeader(http.StatusNotFound)
	w.Write([]byte(notFoundPage))
}
