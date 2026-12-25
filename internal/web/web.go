// Package web holds the browser page, built into the binary.
package web

import (
	"embed"
	"encoding/json"
	"html"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
)

// Files holds the media page: index.html, app.js, the timeline (timeline.js), the viewer (viewer.js) and its growing
// clip (clip.js), the agent drawer (drawer.js), the plan cards (plans.js),
// the on/off and delete buttons of the applied list (edits.js) and style.css.
//
//go:embed index.html app.js timeline.js clip.js viewer.js drawer.js plans.js edits.js style.css
var Files embed.FS

var (
	pageButton = regexp.MustCompile(`(?s)<(?:button|a)\b([^>]*)>(.*?)</(?:button|a)>`)
	buttonHelp = regexp.MustCompile(`data-help="([^"]*)"`)
	markup     = regexp.MustCompile(`<[^>]*>`)
	madeButton = regexp.MustCompile(`(?s)const (\w+Buttons) = (\[\n.*?\n\]);`)
)

// Buttons lists the page's buttons, one line each with the name the page shows and what the button does. The names come
// from the page itself: the data-help buttons of index.html and the Buttons lists of the scripts, which also have the
// buttons whose name changes. agent is the chat agent in use, Claude or Codex, whose restart button the page shows.
func Buttons(agent string) string {
	var list strings.Builder
	add := func(name, help string) { list.WriteString("- " + name + ": " + help + ".\n") }
	page, _ := Files.ReadFile("index.html") // embedded, so it is there
	for _, m := range pageButton.FindAllSubmatch(page, -1) {
		if help := buttonHelp.FindSubmatch(m[1]); help != nil {
			name := strings.Join(strings.Fields(markup.ReplaceAllString(string(m[2]), "")), " ")
			add(html.UnescapeString(name), html.UnescapeString(string(help[1])))
		}
	}
	for _, file := range []string{"app.js", "timeline.js", "drawer.js", "plans.js", "edits.js"} {
		script, _ := Files.ReadFile(file)
		for _, m := range madeButton.FindAllSubmatch(script, -1) {
			var rows [][3]string
			if json.Unmarshal(m[2], &rows) != nil {
				continue // a test checks that each list is JSON
			}
			for _, row := range rows {
				if string(m[1]) != "restartButtons" || row[0] == agent {
					add(row[1], row[2])
				}
			}
		}
	}
	return list.String()
}

// ServeFiles serves a page asset from the caller's web filesystem.
func ServeFiles(w http.ResponseWriter, r *http.Request, files fs.FS) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; "+
		"form-action 'none'; frame-ancestors 'none'; media-src 'self' blob:")
	http.FileServerFS(files).ServeHTTP(w, r)
}
