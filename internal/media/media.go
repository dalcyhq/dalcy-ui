// Package media is the open-folder view and the timeline: it lists the media files at the top of the folder, probes
// each with `dalcy probe`, makes each video's `dalcy sheet`, makes a project with New edit, loads the project with
// `dalcy check`, and serves the page.
package media

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// mediaExts are the file types listed and probed.
var mediaExts = map[string]struct{}{".mp4": {}, ".mov": {}, ".mkv": {}, ".m4v": {}, ".webm": {}, ".avi": {},
	".mxf": {}, ".m4a": {}, ".wav": {}, ".mp3": {}, ".aac": {}, ".flac": {}, ".png": {}, ".jpg": {}, ".jpeg": {}}

// Runner runs a dalcy command in a sandbox profile; *sandbox.Launcher is one.
type Runner interface {
	Run(ctx context.Context, p sandbox.Profile, folder string, args ...string) (sandbox.Result, error)
}

// File is one media file as the page shows it.
type File struct {
	Name     string          `json:"name"`
	Size     int64           `json:"size"`
	Probe    json.RawMessage `json:"probe,omitempty"` // dalcy probe's entry for the file
	Sheet    string          `json:"sheet,omitempty"` // artifact URL of the file's sheet
	Tiles    json.RawMessage `json:"tiles,omitempty"` // the sheet's tile times
	Error    string          `json:"error,omitempty"`
	SheetErr string          `json:"sheet_error,omitempty"`
	Done     bool            `json:"done"`
}

// Listing is the state of the media page. Rev grows with every change, so the page keeps the newest listing whether
// it comes from an event or from /api/media.
type Listing struct {
	Rev    int    `json:"rev"`
	Folder string `json:"folder"`
	Files  []File `json:"files"`
}

// App serves one folder's media page.
type App struct {
	folder string
	run    Runner
	web    fs.FS
	sheets sync.Mutex // sheets of one folder share sheet.graph.txt, sheet.log and label files, so they run one at a time

	mu       sync.Mutex
	lists    map[*server.Session]*Listing
	projects map[*server.Session]Project
	sels     map[*server.Session]*Selection
	seqs     map[*server.Session]int64 // the highest selection seq each page sent; it outlives a project reload
}

// New returns the app for an absolute folder. web holds index.html, app.js and style.css.
func New(folder string, run Runner, web fs.FS) *App {
	return &App{folder: folder, run: run, web: web, lists: map[*server.Session]*Listing{},
		projects: map[*server.Session]Project{}, sels: map[*server.Session]*Selection{},
		seqs: map[*server.Session]int64{}}
}

// StartSession starts the open-folder job for the session. A launch token makes one session, so listings are kept
// until the server stops.
func (a *App) StartSession(s *server.Session) {
	l := &Listing{Folder: filepath.Base(a.folder), Files: []File{}}
	a.mu.Lock()
	a.lists[s] = l
	a.mu.Unlock()
	go a.open(s, l)
	go a.load(s)
}

// update changes the listing under the lock and sends the whole listing to the page.
func (a *App) update(s *server.Session, l *Listing, change func()) {
	a.mu.Lock()
	change()
	l.Rev++
	b, _ := json.Marshal(l) // a Listing always marshals
	a.mu.Unlock()
	_ = s.Publish("media", json.RawMessage(b))
}

func (a *App) open(s *server.Session, l *Listing) {
	files, err := listMedia(a.folder)
	a.update(s, l, func() {
		l.Files = files
		if err != nil {
			l.Files = []File{{Name: ".", Error: err.Error(), Done: true}}
		}
	})
	for i := range files {
		probe, perr := a.probe(s.Context(), files[i].Name)
		a.update(s, l, func() { l.Files[i].Probe, l.Files[i].Error = probe, perr })
	}
	for i := range files {
		url, tiles, serr := "", json.RawMessage(nil), ""
		if l.Files[i].Error == "" && hasPicture(l.Files[i].Probe) {
			url, tiles, serr = a.sheet(s.Context(), s, files[i].Name)
		}
		a.update(s, l, func() { f := &l.Files[i]; f.Sheet, f.Tiles, f.SheetErr, f.Done = url, tiles, serr, true })
	}
}

// listMedia lists the regular files at the top of the folder with a media extension. Symlinks are left out.
func listMedia(folder string) ([]File, error) {
	des, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	files := []File{}
	for _, de := range des {
		if _, ok := mediaExts[strings.ToLower(path.Ext(de.Name()))]; !ok || !de.Type().IsRegular() {
			continue
		}
		if info, err := de.Info(); err == nil {
			files = append(files, File{Name: de.Name(), Size: info.Size()})
		}
	}
	return files, nil
}

// arg keeps a file name from being read as a flag.
func arg(name string) string {
	if strings.HasPrefix(name, "-") {
		return "./" + name
	}
	return name
}

// probe runs `dalcy probe --json` on one file. dalcy fails the whole call when any file is not media, so each file
// gets its own run.
func (a *App) probe(ctx context.Context, name string) (json.RawMessage, string) {
	res, err := a.run.Run(ctx, sandbox.DalcyRead, a.folder, "probe", "--json", arg(name))
	if err != nil {
		return nil, err.Error()
	}
	if res.ExitCode != 0 {
		return nil, diagnostic(res)
	}
	var out struct{ Files []json.RawMessage }
	if err := json.Unmarshal(res.Stdout, &out); err != nil || len(out.Files) != 1 {
		return nil, "dalcy probe printed an unexpected result"
	}
	return out.Files[0], ""
}

// sheet runs `dalcy sheet --json` on one file and registers the image for the session.
func (a *App) sheet(ctx context.Context, s *server.Session, name string) (string, json.RawMessage, string) {
	a.sheets.Lock()
	res, err := a.run.Run(ctx, sandbox.DalcyRead, a.folder, "sheet", "--json", arg(name))
	a.sheets.Unlock()
	if err != nil {
		return "", nil, err.Error()
	}
	if res.ExitCode != 0 {
		return "", nil, diagnostic(res)
	}
	var out struct {
		Output string
		Tiles  json.RawMessage
	}
	if err := json.Unmarshal(res.Stdout, &out); err != nil {
		return "", nil, "dalcy sheet printed an unexpected result"
	}
	rel, err := filepath.Rel(a.folder, out.Output)
	if err != nil || !filepath.IsAbs(out.Output) || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", nil, "dalcy wrote the sheet outside the folder"
	}
	url, err := s.Register(rel)
	if err != nil {
		return "", nil, err.Error()
	}
	return url, out.Tiles, ""
}

func hasPicture(probe json.RawMessage) bool {
	var p struct{ Video *struct{} }
	return json.Unmarshal(probe, &p) == nil && p.Video != nil
}

// diagnostic returns the first message of the diagnostics dalcy prints when a command fails.
func diagnostic(res sandbox.Result) string {
	var out struct{ Diagnostics []struct{ Message string } }
	for _, b := range [][]byte{res.Stderr, res.Stdout} {
		if json.Unmarshal(b, &out) == nil && len(out.Diagnostics) > 0 {
			return out.Diagnostics[0].Message
		}
	}
	return fmt.Sprintf("dalcy exited with status %d", res.ExitCode)
}

// ServeSession serves the page, its assets, the listing and the project, and takes New edit and the selection.
func (a *App) ServeSession(w http.ResponseWriter, r *http.Request, s *server.Session) {
	switch r.Method + " " + r.URL.Path {
	case "POST /api/edit/new":
		a.newEdit(w, s)
	case "POST /api/selection":
		a.selectionPost(w, r, s)
	case "GET /api/media", "GET /api/project":
		a.mu.Lock()
		state := map[string]any{"/api/media": a.lists[s], "/api/project": a.projects[s]}[r.URL.Path]
		b, _ := json.Marshal(state) // a Listing and a Project always marshal
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Dalcy-CSRF", s.CSRF())
		_, _ = w.Write(b)
	case "GET /", "GET /app.js", "GET /timeline.js", "GET /style.css", "GET /chat.html", "GET /chat.js":
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; "+
			"form-action 'none'; frame-ancestors 'none'")
		http.FileServerFS(a.web).ServeHTTP(w, r)
	default:
		http.NotFound(w, r)
	}
}
