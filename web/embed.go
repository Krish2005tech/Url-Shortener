// Package web embeds the built React app (web/dist) into the Go binary.
// Build it first with: npm ci && npm run build (in this folder).
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built frontend: index.html and assets/.
func Dist() (fs.FS, error) {
	return fs.Sub(dist, "dist")
}
