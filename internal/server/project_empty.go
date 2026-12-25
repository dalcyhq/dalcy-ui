package server

import (
	"fmt"
	"net/http"

	"github.com/dalcyhq/dalcy-ui/internal/web"
)

type emptyProject struct{}

func emptyProjectApp() ProjectApp {
	return ProjectApp{App: emptyProject{}, Busy: func() bool { return false }, Wait: func() {},
		Current: func(w http.ResponseWriter, s *Session, token int64) bool {
			if token > 0 && token == s.emptyPage.Load() {
				return true
			}
			w.Header().Set("X-Dalcy-Page", "stale")
			http.Error(w, "Reload the page to work here.", http.StatusGone)
			return false
		}}
}

func (emptyProject) StartSession(*Session) {}

func (emptyProject) ServeSession(w http.ResponseWriter, r *http.Request, s *Session) {
	switch r.Method + " " + r.URL.Path {
	case "POST /api/page":
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"token":%d}`, s.emptyPage.Add(1))
	case "GET /api/project", "GET /api/media":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Dalcy-CSRF", s.CSRF())
		_, _ = fmt.Fprint(w, `{"state":"none","files":[],"folder":""}`)
	case "GET /", "GET /app.js", "GET /timeline.js", "GET /clip.js", "GET /viewer.js", "GET /drawer.js", "GET /plans.js",
		"GET /style.css":
		web.ServeFiles(w, r, web.Files)
	default:
		http.NotFound(w, r)
	}
}
