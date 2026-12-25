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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
	"github.com/dalcyhq/dalcy-ui/internal/web"
)

// mediaExts are the file types listed and probed, and the ones that the page may add to the folder. The picker in
// index.html offers the same.
var mediaExts = map[string]struct{}{".mp4": {}, ".mov": {}, ".mkv": {}, ".m4v": {}, ".webm": {}, ".avi": {},
	".mxf": {}, ".m4a": {}, ".wav": {}, ".mp3": {}, ".aac": {}, ".flac": {}, ".png": {}, ".jpg": {}, ".jpeg": {}}

// Runner runs a dalcy command in a sandbox profile, or in DalcyRead with a folder of its own mounted at dalcy's fixed
// output folder; *sandbox.Launcher is one.
type Runner interface {
	Run(ctx context.Context, p sandbox.Profile, folder string, args ...string) (sandbox.Result, error)
	RunInto(ctx context.Context, p sandbox.Profile, folder, out string, into *os.File, args ...string) (sandbox.Result,
		error)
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
	queue  chan struct{} // holds the one job that runs (or applies a plan) at a time; enter takes it
	// writes is held by whoever is replacing the project file. A render does not hold it, so an edit does not wait for one.
	writes sync.Mutex
	// settled runs settleHistory once, before the first session can change the project.
	settled sync.Once
	// interrupt is nil except in a test, see interrupted.
	interrupt    func(at string) error
	machine      *machine
	sheetMu      sync.Mutex
	sheetLookups *sync.WaitGroup // cache lookups admitted by the sheet that owns queue
	work         projectWork     // every goroutine that runs dalcy
	cleanup      sync.WaitGroup
	times        projectTimes
	hashes       hashCache // the SHA-256 of the files previews read
	spareDisk    int64     // the free disk space under which no preview segment is saved
	// uploading is held while a file is added to the folder: one upload at a time.
	uploading sync.Mutex

	mu            sync.Mutex
	lists         map[*server.Session]*Listing
	owners        map[*server.Session]*projectOwner // the running ones
	projects      map[*server.Session]Project       // written only by the session's owner
	sels          map[*server.Session]*Selection
	jobs          map[*server.Session][]*Job
	views         map[*server.Session]map[string]*view
	jobRev        map[*server.Session]int64
	tokens        map[*server.Session]int64 // the newest page token each session gave
	plans         map[*server.Session][]*Card
	planRev       map[*server.Session]int64
	applyRefusals map[*server.Session]applyRefusal
	uncovered     map[*server.Session]uncoveredEdit
	planN         int64                      // the folder's last card number
	jobDirs       map[*server.Session]string // each session's folder of job folders, which goes when the session ends
	jobN          int64                      // the last job folder's number
	ahead         *aheadRender               // the render beside the queue, until it ends or a background job takes it
	aheadStopped  time.Time                  // when lack of room last stopped one
	entering      int                        // how many wait in enter
}

// New returns the app for an absolute folder. web holds index.html, app.js and style.css.
func New(folder string, run Runner, web fs.FS) *App {
	return &App{folder: folder, run: run, web: web, queue: make(chan struct{}, 1), times: defaultProjectTimes,
		machine: newMachine(), spareDisk: progressiveCacheSpareDisk, lists: map[*server.Session]*Listing{}, owners: map[*server.Session]*projectOwner{},
		projects: map[*server.Session]Project{}, sels: map[*server.Session]*Selection{},
		jobs: map[*server.Session][]*Job{}, views: map[*server.Session]map[string]*view{},
		jobRev: map[*server.Session]int64{}, tokens: map[*server.Session]int64{}, plans: map[*server.Session][]*Card{},
		planRev: map[*server.Session]int64{}, applyRefusals: map[*server.Session]applyRefusal{},
		jobDirs: map[*server.Session]string{}, uncovered: map[*server.Session]uncoveredEdit{}}
}

// StartSession starts the open-folder job for the session. A launch token makes one session, so listings are kept
// until the server stops.
func (a *App) StartSession(s *server.Session) {
	l := &Listing{Folder: filepath.Base(a.folder), Files: []File{}}
	a.mu.Lock()
	a.lists[s] = l
	a.mu.Unlock()
	a.work.Go(func() { a.open(s, l) })
	a.ownProject(s)
	a.cleanup.Go(func() { sweepChecks(s) })
}

type projectWork struct {
	sync.WaitGroup
	active atomic.Int64
}

func (w *projectWork) Go(f func()) {
	w.active.Add(1)
	w.WaitGroup.Go(func() {
		defer w.active.Add(-1)
		f()
	})
}

// Busy reports whether the app has any media work queued or running.
func (a *App) Busy() bool { return a.work.active.Load() != 0 }

// Wait drains media work and its cleanup after all sessions are cancelled.
func (a *App) Wait() {
	a.work.Wait()
	a.cleanup.Wait()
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
			url, tiles, serr = a.sheet(s, files[i].Name)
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

// sheet runs `dalcy sheet --json` on one file as a job and returns the image's URL and the tile times.
func (a *App) sheet(s *server.Session, name string) (string, json.RawMessage, string) {
	j := &Job{Kind: "sheet", Name: name}
	b, _, ok := a.runJob(s.Context(), s, j, ".dalcy/preview", "sheet", "--json", arg(name))
	if !ok {
		return "", nil, j.Error
	}
	var out struct{ Tiles json.RawMessage }
	_ = json.Unmarshal(b, &out) // runJob read b as JSON
	return j.Files["image"], out.Tiles, ""
}

func hasPicture(probe json.RawMessage) bool {
	var p struct{ Video *struct{} }
	return json.Unmarshal(probe, &p) == nil && p.Video != nil
}

// dalcyDiagnostic is one of the diagnostics dalcy prints. dalcy sets the severity to "error" or "warning".
type dalcyDiagnostic struct{ Severity, Code, Path, Message string }

func (d dalcyDiagnostic) String() string {
	text := d.Message
	if d.Path != "" {
		text = d.Path + ": " + text
	}
	if d.Severity == "warning" {
		text = "warning: " + text
	}
	return text
}

// diagnostics returns what dalcy printed when a command failed, the errors before the warnings.
func diagnostics(res sandbox.Result) []dalcyDiagnostic {
	for _, b := range [][]byte{res.Stderr, res.Stdout} {
		var out struct{ Diagnostics []dalcyDiagnostic }
		if json.Unmarshal(b, &out) == nil && len(out.Diagnostics) > 0 {
			warning := func(d dalcyDiagnostic) bool { return d.Severity == "warning" }
			warnings := slices.DeleteFunc(slices.Clone(out.Diagnostics), func(d dalcyDiagnostic) bool { return !warning(d) })
			return append(slices.DeleteFunc(out.Diagnostics, warning), warnings...)
		}
	}
	return nil
}

// diagnostic returns every diagnostic of a failed command, one on a line.
func diagnostic(res sandbox.Result) string {
	var lines []string
	for _, d := range diagnostics(res) {
		lines = append(lines, d.String())
	}
	if len(lines) == 0 {
		return fmt.Sprintf("dalcy exited with status %d", res.ExitCode)
	}
	return strings.Join(lines, "\n")
}

// ServeSession serves the page, its assets, the listing and the project, and takes New edit and the selection.
func (a *App) ServeSession(w http.ResponseWriter, r *http.Request, s *server.Session) {
	switch r.Method + " " + r.URL.Path {
	case "POST /api/edit/new":
		a.newEdit(w, r, s)
	case "POST /api/page":
		a.pagePost(w, s)
	case "POST " + server.UploadPath:
		a.upload(w, r, s)
	case "POST /api/selection":
		a.selectionPost(w, r, s)
	case "POST /api/edits":
		a.editPost(w, r, s)
	case "POST /api/view":
		a.viewPost(w, r, s)
	case "POST /api/plan", "POST /api/plan/preview", "POST /api/plan/apply", "POST /api/plan/apply-status",
		"POST /api/plan/discard":
		a.planPost(w, r, s, strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/"), "plan/"))
	case "GET /api/progressive-cache":
		listing, err := a.ProgressiveCache(r.Context(), s)
		if err != nil {
			http.Error(w, "saved preview ranges could not be checked", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		b, _ := json.Marshal(listing)
		_, _ = w.Write(b)
	case "GET /api/media", "GET /api/project", "GET /api/jobs", "GET /api/plans":
		a.mu.Lock()
		state := map[string]any{"/api/media": a.lists[s], "/api/project": a.projects[s], "/api/jobs": a.jobsLocked(s),
			"/api/plans": a.cardsLocked(s)}
		b, _ := json.Marshal(state[r.URL.Path]) // a Listing, a Project and jobs always marshal
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Dalcy-CSRF", s.CSRF())
		_, _ = w.Write(b)
	case "GET /", "GET /app.js", "GET /timeline.js", "GET /clip.js", "GET /viewer.js", "GET /drawer.js", "GET /plans.js",
		"GET /edits.js",
		"GET /style.css":
		web.ServeFiles(w, r, a.web)
	default:
		http.NotFound(w, r)
	}
}
