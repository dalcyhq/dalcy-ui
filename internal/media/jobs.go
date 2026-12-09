package media

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// Job is one dalcy command that writes .dalcy/preview/, or a plan's preview folder, as the progress strip shows it.
// Sheets, drafts, stills and scopes reuse file names, and a plan's preview records what it read, so the folder runs
// them one at a time.
type Job struct {
	Token   int64             `json:"token"`          // the page token of the request; 0 for a sheet
	ID      int64             `json:"id"`             // the page's request seq; 0 for a sheet
	Kind    string            `json:"kind"`           // sheet, draft, still or scope
	Plan    string            `json:"plan,omitempty"` // the plan a draft or still previews
	Name    string            `json:"name,omitempty"` // a sheet's file
	From    int               `json:"from"`           // program frames: a draft's range [from, to), or the frame
	To      int               `json:"to"`
	State   string            `json:"state"`     // waiting, running, done, failed, superseded, stopped or discarded
	Elapsed float64           `json:"elapsed_s"` // seconds it has run, as of this answer
	Error   string            `json:"error,omitempty"`
	Files   map[string]string `json:"files,omitempty"` // artifact URLs: video, image, waveform or vectorscope

	started, ended time.Time
	keep           string // a card's preview folder its files move to, if any
}

// roles names the files each kind of job registers, by the key dalcy prints them under.
var roles = map[string]map[string]string{"sheet": {"output": "image"}, "draft": {"output": "video"},
	"still": {"output": "image"}, "scope": {"waveform": "waveform", "vectorscope": "vectorscope"}}

// view is one kind of a session's numbered requests: "selection", "viewer" (drafts and stills) or "scope" (Check
// with dalcy). token and seq name the newest request it took; cancel stops its current job.
type view struct {
	token, seq int64
	cancel     context.CancelFunc
}

// pagePost gives a loading page its token: a number from the session's own counter, above every token before it.
// The page sends it with each request, and the server answers it in X-Dalcy-Token.
func (a *App) pagePost(w http.ResponseWriter, s *server.Session) {
	a.mu.Lock()
	a.tokens[s]++
	t := a.tokens[s]
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"token": %d}`, t)
}

// current answers a request of a page that is not the session's newest with 410 and X-Dalcy-Page: stale, and of a
// token the session never gave with 400 and X-Dalcy-Page: unknown, and reports whether the request may go on. It
// echoes the token, so the page can tell its answers. a.mu is held.
func (a *App) current(w http.ResponseWriter, s *server.Session, token int64) bool {
	w.Header().Set("X-Dalcy-Token", strconv.FormatInt(token, 10))
	switch {
	case token >= 1 && token < a.tokens[s]:
		w.Header().Set("X-Dalcy-Page", "stale")
		http.Error(w, "another page of this session loaded later; reload this one to work here", http.StatusGone)
	case token < 1 || token > a.tokens[s]:
		w.Header().Set("X-Dalcy-Page", "unknown")
		http.Error(w, "the request names a page token this session never gave", http.StatusBadRequest)
	default:
		return true
	}
	return false
}

// Current is current for other apps' routes: it refuses a request of a page that is not the session's newest, or of a
// token the session never gave, and reports whether the request may go on.
func (a *App) Current(w http.ResponseWriter, s *server.Session, token int64) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.current(w, s, token)
}

// Revision is the revision of the session's loaded project, or "" when none is loaded.
func (a *App) Revision(s *server.Session) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.projects[s].revision
}

// take reports whether the request (token, seq) is newer than the newest the kind took, and records it if so. Each
// kind keeps its own; a request is ordered by its page's token first, so no request of an older page replaces a
// newer page's, and a resend or late copy of a request already taken changes nothing. a.mu is held.
func (a *App) take(s *server.Session, kind string, token, seq int64) (*view, bool) {
	if a.views[s] == nil {
		a.views[s] = map[string]*view{}
	}
	v := a.views[s][kind]
	if v == nil {
		v = &view{}
		a.views[s][kind] = v
	}
	if token < v.token || token == v.token && seq <= v.seq {
		return v, false
	}
	v.token, v.seq = token, seq
	return v, true
}

// jobList is the session's jobs as the strip gets them. rev grows with every change, so the page keeps the newest
// list when an answer to GET /api/jobs and a jobs event arrive out of order.
type jobList struct {
	Rev  int64 `json:"rev"`
	Jobs []Job `json:"jobs"`
}

// jobsLocked returns the session's jobs with each one's elapsed time as of now. a.mu is held.
func (a *App) jobsLocked(s *server.Session) jobList {
	out := []Job{}
	for _, j := range a.jobs[s] {
		c := *j
		if end := c.ended; !c.started.IsZero() {
			if end.IsZero() {
				end = time.Now()
			}
			c.Elapsed = math.Round(end.Sub(c.started).Seconds()*10) / 10
		}
		out = append(out, c)
	}
	return jobList{a.jobRev[s], out}
}

// setJob changes a job under the lock and sends the session's jobs.
func (a *App) setJob(s *server.Session, j *Job, change func()) {
	a.mu.Lock()
	change()
	a.jobRev[s]++
	jobs := a.jobsLocked(s)
	a.mu.Unlock()
	_ = s.Publish("jobs", jobs)
}

// runJob runs the job's dalcy command once the folder's queue is free and registers the files it wrote under out
// ("" for .dalcy/preview/). It returns dalcy's output when the job is done. When ctx ends first the job is
// "superseded" (by a newer request of its viewer) or "stopped" (its session ended), and a job that ends while waiting
// never runs. A plan's preview (out set) runs under the read-set recorder and returns its record; a preview whose read
// set is not known is "discarded".
func (a *App) runJob(ctx context.Context, s *server.Session, j *Job, out string, args ...string) ([]byte, record,
	bool) {
	a.setJob(s, j, func() { // the strip keeps the last 12 jobs
		j.State, a.jobs[s] = "waiting", append(a.jobs[s], j)
		a.jobs[s] = a.jobs[s][max(len(a.jobs[s])-12, 0):]
	})
	end := func(state, msg string) ([]byte, record, bool) {
		a.setJob(s, j, func() { j.State, j.Error, j.ended = state, msg, time.Now() })
		return nil, record{}, false
	}
	stopped := func() ([]byte, record, bool) {
		if s.Context().Err() != nil {
			return end("stopped", "the session ended")
		}
		return end("superseded", "a newer request replaced it")
	}
	select {
	case a.queue <- struct{}{}:
		defer func() { <-a.queue }()
	case <-ctx.Done():
		return stopped()
	}
	if ctx.Err() != nil {
		return stopped()
	}
	var rec *recorder
	if out != "" {
		var err error
		err = a.inRoot(func(r *os.Root) error { return r.MkdirAll(out, 0o700) }) // made before the watches
		if err == nil {
			rec, err = watch(a.folder, out)
		}
		if err != nil {
			return end("discarded", err.Error())
		}
		defer rec.close()
	}
	a.setJob(s, j, func() { j.State, j.started = "running", time.Now() })
	res, err := a.run.Run(ctx, sandbox.DalcyRead, a.folder, args...)
	switch {
	case ctx.Err() != nil:
		return stopped()
	case err != nil:
		return end("failed", err.Error())
	case res.ExitCode != 0:
		return end("failed", diagnostic(res))
	}
	var printed map[string]any
	files := map[string]string{}
	if err := json.Unmarshal(res.Stdout, &printed); err != nil {
		return end("failed", "dalcy "+j.Kind+" printed an unexpected result")
	}
	var r record
	if rec != nil {
		if r, err = rec.finish(&a.hashes); err != nil {
			return end("discarded", err.Error())
		}
	}
	for key, role := range roles[j.Kind] {
		file, _ := printed[key].(string)
		url, err := a.artifact(s, cmp.Or(out, ".dalcy/preview"), j.keep, file)
		if err != nil {
			return end("failed", err.Error())
		}
		files[role] = url
	}
	a.setJob(s, j, func() { j.State, j.Files, j.ended = "done", files, time.Now() })
	return res.Stdout, r, true
}

// artifact registers a file dalcy wrote, which must be under dir, a folder of .dalcy/. With keep, a copy of the file
// in that folder, where no later job writes, is registered instead; the file dalcy wrote stays for whoever else
// shows it, such as the viewer. runJob calls it while the job still holds the queue, so no other job has written
// over the file yet.
func (a *App) artifact(s *server.Session, dir, keep, file string) (string, error) {
	rel, err := filepath.Rel(filepath.Join(a.folder, dir), file)
	if err != nil || !filepath.IsAbs(file) || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", errors.New("dalcy wrote a preview outside " + dir + "/")
	}
	rel = filepath.Join(dir, rel)
	if keep != "" {
		to := filepath.Join(keep, filepath.Base(rel))
		if err = a.inRoot(func(r *os.Root) error {
			b, err := r.ReadFile(rel)
			return cmp.Or(err, r.MkdirAll(keep, 0o700), r.WriteFile(to, b, 0o600))
		}); err != nil {
			return "", err
		}
		rel = to
	}
	return s.Register(rel)
}

// viewPost takes a viewer request: a draft of the program around a frame, a still of it, or dalcy's scopes of it.
// Each request carries a seq. A viewer starts a job only for a seq higher than any it took, and answers a lower or
// equal one with no change, so the page can send a request again without starting it twice. A new job of a viewer
// supersedes the one before it, which stops before the new one starts.
func (a *App) viewPost(w http.ResponseWriter, r *http.Request, s *server.Session) {
	var req struct {
		Token    int64
		Seq      int64
		Kind     string
		Revision string
		Frame    int
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || roles[req.Kind] == nil || req.Kind == "sheet" {
		http.Error(w, "a viewer request takes token, seq, kind (draft, still or scope), revision and frame", 400)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.current(w, s, req.Token) {
		return
	}
	p := a.projects[s]
	if p.State != "ready" || p.revision != req.Revision {
		http.Error(w, "the request names a revision that is not loaded", http.StatusConflict)
		return
	}
	if req.Frame < 0 || req.Frame >= p.frames {
		http.Error(w, fmt.Sprintf("frame %d is outside the program (0 to %d)", req.Frame, p.frames-1), 400)
		return
	}
	v, newer := a.take(s, map[bool]string{true: "scope", false: "viewer"}[req.Kind == "scope"], req.Token, req.Seq)
	if !newer {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if v.cancel != nil {
		v.cancel()
	}
	ctx, cancel := context.WithCancel(s.Context())
	v.cancel = cancel
	j := &Job{Token: req.Token, ID: req.Seq, Kind: req.Kind, From: req.Frame, To: req.Frame + 1}
	args := []string{req.Kind, "--at", fmt.Sprintf("%df", req.Frame), "--json"}
	if req.Kind == "draft" { // from one second before the frame to four after it
		j.From, j.To = max(req.Frame-p.fps, 0), min(req.Frame+4*p.fps, p.frames)
		args = []string{"render", "--range", fmt.Sprintf("%df-%df", j.From, j.To), "--draft", "--json"}
	}
	a.work.Go(func() {
		defer cancel()
		a.runJob(ctx, s, j, "", args...)
	})
	w.WriteHeader(http.StatusNoContent)
}

// inRoot runs f on the folder's os.Root: every file the server itself writes, reads or removes goes through it.
func (a *App) inRoot(f func(*os.Root) error) error {
	root, err := os.OpenRoot(a.folder)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return f(root)
}
