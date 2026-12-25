// Package web holds the browser page, built into the binary.
package web

import (
	"embed"
	"io/fs"
	"net/http"
)

// Files holds the media page: index.html, app.js, the timeline (timeline.js), the viewer (viewer.js) and its growing
// clip (clip.js), the agent drawer (drawer.js), the plan cards (plans.js),
// the on/off and delete buttons of the applied list (edits.js) and style.css.
//
//go:embed index.html app.js timeline.js clip.js viewer.js drawer.js plans.js edits.js style.css
var Files embed.FS

// ServeFiles serves a page asset from the caller's web filesystem.
func ServeFiles(w http.ResponseWriter, r *http.Request, files fs.FS) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; "+
		"form-action 'none'; frame-ancestors 'none'; media-src 'self' blob:")
	http.FileServerFS(files).ServeHTTP(w, r)
}
