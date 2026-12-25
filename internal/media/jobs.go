package media

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// Job is one dalcy command that writes a sheet, draft, still, scope or final render, as the progress strip shows it. dalcy writes them
// under fixed names in .dalcy/preview/ or a plan's preview folder; each job has a folder of its own mounted there, so
// no job writes over another's files. A plan's preview records what it read, so the folder runs jobs one at a time,
// but for an aheadRender.
type Job struct {
	Token int64  `json:"token"`          // the page token of the request; 0 for a sheet
	ID    int64  `json:"id"`             // the page's request seq; 0 for a sheet
	Kind  string `json:"kind"`           // sheet, draft, still, scope or final
	Plan  string `json:"plan,omitempty"` // the plan a draft or still previews
	Name  string `json:"name,omitempty"` // a sheet's file, or the name a final is saved under
	Size  int64  `json:"size,omitempty"` // a done final's file size
	// Revision and Length are a final's project revision and its length in seconds, kept with its file.
	Revision          string            `json:"revision,omitempty"`
	Length            float64           `json:"length_s,omitempty"`
	From              int               `json:"from"` // program frames: a draft's range [from, to), or the frame
	To                int               `json:"to"`
	ProgramFrames     int               `json:"-"`
	FPS               int               `json:"fps,omitempty"`
	Progressive       bool              `json:"progressive,omitempty"`
	Background        bool              `json:"-"`
	FullDraft         bool              `json:"-"`
	ReuseSavedRange   bool              `json:"-"`
	CacheStored       bool              `json:"cache_stored,omitempty"`
	CacheMode         string            `json:"cache_mode,omitempty"`
	CacheLookupReason string            `json:"cache_lookup_reason,omitempty"`
	CacheWarning      string            `json:"cache_warning,omitempty"`
	State             string            `json:"state"`     // waiting, running, done, failed, superseded, stopped or discarded
	Elapsed           float64           `json:"elapsed_s"` // seconds it has run, as of this answer
	Error             string            `json:"error,omitempty"`
	Files             map[string]string `json:"files,omitempty"` // artifact URLs: video, image, waveform or vectorscope

	started, ended time.Time
	dir            string // the job's own folder, which its owner removes: the job itself unless it is done
	artifactPath   string // a draft's registered output path relative to the project folder
	viewer         *view
	ahead          *exactPreviewRange // the section to render beside a background job, until that render starts
}

type exactPreviewRange struct {
	From int `json:"from"`
	To   int `json:"to"`
}

// roles names the files each kind of job registers, by the key dalcy prints them under.
var roles = map[string]map[string]string{"sheet": {"output": "image"}, "draft": {"output": "video"},
	"still": {"output": "image"}, "scope": {"waveform": "waveform", "vectorscope": "vectorscope"},
	"final": {"output": "video"}}

// view is one kind of a session's numbered requests: "selection", "viewer" (drafts and stills), "scope" (Check
// with dalcy) or "final" (Render video). token and seq name the newest request it took; cancel stops its current job.
type view struct {
	token, seq    int64
	cancel        context.CancelFunc
	dirs          map[string]string // by kind, the folder of the view's newest done job, which the view owns
	done          *Job              // the job of that folder
	cur           *Job              // the job of the newest request
	series        *previewSeries
	pinned        *Job // the displayed draft kept while background drafts finish
	retiring      map[string]struct{}
	stopRequested bool
}

type displayedDraft struct {
	Token    int64  `json:"token"`
	ID       int64  `json:"id"`
	Revision string `json:"revision"`
}

type previewSeries struct {
	revision string
	token    int64
	next     int
	readset  *record
}

const maxProgressiveSegmentBytes = 64 << 20

// pagePost gives a loading page its token: a number from the session's own counter, above every token before it.
// The page sends it with each request, and the server answers it in X-Dalcy-Token.
func (a *App) pagePost(w http.ResponseWriter, s *server.Session) {
	a.mu.Lock()
	a.tokens[s]++
	t := a.tokens[s]
	if v := a.views[s]["viewer"]; v != nil && v.cur != nil && v.cur.Progressive &&
		(v.cur.State == "waiting" || v.cur.State == "running") {
		v.series = nil
		v.stopRequested = true
		if v.cancel != nil {
			v.cancel()
		}
	}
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
		v = &view{dirs: map[string]string{}}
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
// Final is the newest done final render, which stays after the strip dropped its job, and Render is the job of the
// session's newest Render video request, from any page, in whatever state it is. Preview is the job of the session's
// newest draft or still request, which stays after the strip dropped it.
type jobList struct {
	Rev     int64 `json:"rev"`
	Jobs    []Job `json:"jobs"`
	Final   *Job  `json:"final,omitempty"`
	Render  *Job  `json:"render,omitempty"`
	Preview *Job  `json:"preview,omitempty"`
}

// jobsLocked returns the session's jobs with each one's elapsed time as of now. a.mu is held.
func (a *App) jobsLocked(s *server.Session) jobList {
	snap := func(j *Job) Job {
		c := *j
		if end := c.ended; !c.started.IsZero() {
			if end.IsZero() {
				end = time.Now()
			}
			c.Elapsed = math.Round(end.Sub(c.started).Seconds()*10) / 10
		}
		return c
	}
	l := jobList{Rev: a.jobRev[s], Jobs: []Job{}}
	for _, j := range a.jobs[s] {
		l.Jobs = append(l.Jobs, snap(j))
	}
	if v := a.views[s]["viewer"]; v != nil && v.cur != nil {
		p := snap(v.cur)
		l.Preview = &p
	}
	if v := a.views[s]["final"]; v != nil && v.cur != nil {
		r := snap(v.cur)
		l.Render = &r
		if v.done != nil {
			f := snap(v.done)
			l.Final = &f
		}
	}
	return l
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

// registerJobLocked adds a waiting job to the session's recent jobs. a.mu is held.
func (a *App) registerJobLocked(s *server.Session, j *Job) {
	j.State, j.dir = "waiting", a.jobDir(s)
	a.jobs[s] = append(a.jobs[s], j)
	a.jobs[s] = a.jobs[s][max(len(a.jobs[s])-12, 0):]
	a.jobRev[s]++
}

// runJob serves a verified cached draft or runs the job's dalcy command once the folder's queue is free.
// It registers the files the command wrote under out
// ("" for .dalcy/preview/). It returns dalcy's output when the job is done. When ctx ends first the job is
// "superseded" (by a newer request of its viewer) or "stopped" (its session ended), and a job that ends while waiting
// never runs. A plan's preview (out set) runs under the read-set recorder and returns its record; a preview whose read
// set is not known is "discarded". A final fails unless the project holds the bytes of its revision both before and
// after dalcy runs, so its revision and length are those of the file it rendered.
func (a *App) runJob(ctx context.Context, s *server.Session, j *Job, dst string, args ...string) ([]byte, record, bool) {
	a.mu.Lock()
	if j.dir == "" {
		a.registerJobLocked(s, j)
	}
	jobs := a.jobsLocked(s)
	a.mu.Unlock()
	_ = s.Publish("jobs", jobs)
	end := func(state, msg string) ([]byte, record, bool) {
		if state == "failed" || state == "discarded" {
			a.dropAhead(j) // nothing comes to take over the section after a section that failed
		}
		a.setJob(s, j, func() { j.State, j.Error, j.ended = state, msg, time.Now() })
		_ = a.remove(j.dir) // nothing shows a job that is not done
		return nil, record{}, false
	}
	stopped := func() ([]byte, record, bool) {
		state, msg := stoppedJob(s)
		a.mu.Lock()
		if j.viewer != nil && j.viewer.cur == j && j.viewer.stopRequested {
			state, msg = "stopped", "stopped by the user"
		}
		a.mu.Unlock()
		return end(state, msg)
	}
	useCache := func(sheet *sync.WaitGroup) (bool, bool) {
		if sheet != nil {
			defer sheet.Done()
		}
		url, ok := a.loadDraftCache(ctx, s, j, args)
		if !ok {
			return false, false
		}
		return true, a.finishJob(ctx, s, j, map[string]string{"video": url}, 0)
	}
	rangeSettings, rangeCacheable := a.progressiveCacheConfig(j)
	rangeCacheable = rangeCacheable && !j.Progressive && !j.FullDraft && j.From >= 0 && j.To > j.From &&
		j.To-j.From <= 5*max(j.FPS, 1)
	useSavedRange := func() (bool, bool) {
		cached, hit, mode, reason, err := a.lookupProgressiveSegment(ctx, j, rangeSettings, j.dir)
		a.setJob(s, j, func() { j.CacheLookupReason = reason })
		if err != nil {
			if errors.Is(err, errProgressiveCacheSafety) {
				_, _, done := end("failed", err.Error())
				return true, done
			}
			a.setJob(s, j, func() { j.CacheWarning = progressiveCacheUnavailableMessage })
			return false, false
		}
		if !hit {
			return false, false
		}
		a.mu.Lock()
		j.CacheMode = mode
		a.mu.Unlock()
		if !cached.stillContext(ctx, a.folder, &a.hashes) || !a.holds(j.Revision) {
			_, _, done := end("failed", "project inputs changed while restoring the saved preview range")
			return true, done
		}
		url, err := s.Register(filepath.Join(j.dir, "draft.mp4"))
		if err != nil {
			_, _, done := end("failed", "saved preview range could not be served: "+err.Error())
			return true, done
		}
		if !cached.stillContext(ctx, a.folder, &a.hashes) || !a.holds(j.Revision) {
			_, _, done := end("failed", "project inputs changed while serving the saved preview range")
			return true, done
		}
		a.mu.Lock()
		j.artifactPath = filepath.Join(j.dir, "draft.mp4")
		j.CacheStored = true
		j.CacheMode = mode
		j.CacheWarning = ""
		a.mu.Unlock()
		return true, a.finishJob(ctx, s, j, map[string]string{"video": url}, 0)
	}
	// seriesReadset is what the sections before j read, or every source of the project when j is the first.
	seriesReadset := func() (record, error) {
		a.mu.Lock()
		series := j.viewer.series
		if series != nil && series.revision == j.Revision && series.token == j.Token && series.readset != nil {
			defer a.mu.Unlock()
			return *series.readset, nil
		}
		a.mu.Unlock()
		return a.projectMediaReadset(ctx, s, j)
	}
	setSeriesReadset := func(r record) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if series := j.viewer.series; j.viewer.cur == j && series != nil && series.revision == j.Revision &&
			series.token == j.Token {
			series.readset = &r
		}
	}
	// serveSavedSection serves the saved section that a lookup put in j's folder. It returns why it could not.
	serveSavedSection := func(cached record, mode string) (string, string) {
		if !cached.stillContext(ctx, a.folder, &a.hashes) || !a.holds(j.Revision) {
			return "", "project inputs changed while restoring the saved preview segment"
		}
		url, err := s.Register(filepath.Join(j.dir, "draft.mp4"))
		if err != nil {
			return "", "saved preview segment could not be served: " + err.Error()
		}
		if !cached.stillContext(ctx, a.folder, &a.hashes) || !a.holds(j.Revision) {
			return "", "project inputs changed while serving the saved preview segment"
		}
		a.mu.Lock()
		j.artifactPath = filepath.Join(j.dir, "draft.mp4")
		j.CacheStored = true
		j.CacheMode = mode
		a.mu.Unlock()
		return url, ""
	}
	// useSavedSection serves a saved section of a Full preview without the folder's queue, which a sheet or a render may
	// hold for long. Anything but a hit is left to the lookup that j makes once it holds the queue, which reports it.
	useSavedSection := func() (bool, bool) {
		settings, ok := a.progressiveCacheConfig(j)
		if !ok {
			return false, false
		}
		previous, err := seriesReadset()
		if err != nil || !previous.stillContext(ctx, a.folder, &a.hashes) {
			return false, false
		}
		cached, hit, mode, reason, err := a.lookupProgressiveSegment(ctx, j, settings, j.dir)
		if err == nil && hit {
			url, failure := serveSavedSection(cached, mode)
			// A save may have replaced the saved sections, and what they record, since previous was checked.
			if joined, ok := a.joinReadsets(ctx, previous, cached); ok && failure == "" {
				setSeriesReadset(joined)
				a.setJob(s, j, func() { j.CacheLookupReason = reason })
				return true, a.finishJob(ctx, s, j, map[string]string{"video": url}, 0)
			}
		}
		_ = a.remove(j.dir) // a render must not write into a file that is linked to a saved one
		return false, false
	}
	_, cacheable := a.draftSettings(j, args)
	if j.Progressive {
		cacheable = false // every segment must record and match the inputs used by the first segment
	} else if rangeCacheable {
		cacheable = false // exact manual ranges use the shared multi-range cache instead
	}
	if rangeCacheable {
		if hit, done := useSavedRange(); hit {
			return nil, record{}, done
		}
	}
	if j.Progressive {
		if hit, done := useSavedSection(); hit {
			return nil, record{}, done
		}
	}
	if cacheable {
		if sheet := a.joinSheet(); sheet != nil {
			if hit, done := useCache(sheet); hit {
				return nil, record{}, done
			}
		}
	} else if j.ReuseSavedRange {
		a.setJob(s, j, func() { j.CacheLookupReason = progressiveCacheLookupIneligible })
	}
	leave, err := a.enter(ctx, j)
	if err != nil {
		return stopped()
	}
	defer leave()
	a.joinAhead(ctx, s, j)
	if ctx.Err() != nil {
		return stopped()
	}
	if j.Kind == "sheet" {
		defer a.openSheet()()
	}
	if cacheable {
		if hit, done := useCache(nil); hit {
			return nil, record{}, done
		}
		if ctx.Err() != nil {
			return stopped()
		}
	}
	if rangeCacheable {
		if hit, done := useSavedRange(); hit {
			return nil, record{}, done
		}
		if ctx.Err() != nil {
			return stopped()
		}
	}
	var dir *os.File
	if err := a.inRoot(func(r *os.Root) (err error) {
		if err = r.MkdirAll(j.dir, 0o700); err == nil { // made before the watches, which skip it
			dir, err = r.Open(j.dir)
		}
		return err
	}); err != nil {
		return end("failed", err.Error())
	}
	defer func() { _ = dir.Close() }()
	var rec *recorder
	if j.Plan != "" || cacheable || j.Progressive || rangeCacheable {
		var err error
		if rec, err = watch(a.folder, j.dir); err != nil {
			return end("discarded", err.Error())
		}
		defer rec.close()
	}
	if a.jobProjectChanged(j) {
		return a.changed(s, end, "after dalcy-ui checked it")
	}
	var previousReadset *record
	var progressiveReadset record
	if j.Progressive {
		previous, err := seriesReadset()
		if err != nil {
			return end("failed", "project media could not be pinned for the full preview: "+err.Error())
		}
		previousReadset = &previous
		if !previousReadset.stillContext(ctx, a.folder, &a.hashes) {
			return end("failed", "project media changed between preview segments")
		}
		if settings, ok := a.progressiveCacheConfig(j); ok {
			cached, hit, savedMode, reason, err := a.lookupProgressiveSegment(ctx, j, settings, j.dir)
			a.setJob(s, j, func() { j.CacheLookupReason = reason })
			if err != nil {
				if errors.Is(err, errProgressiveCacheSafety) {
					return end("failed", err.Error())
				}
				a.setJob(s, j, func() { j.CacheWarning = progressiveCacheUnavailableMessage })
			}
			if len(cached.files) > 0 {
				joined, ok := a.joinReadsets(ctx, previous, cached)
				if !ok {
					return end("failed", "project media changed between preview segments")
				}
				previousReadset = &joined
				setSeriesReadset(joined)
			}
			if hit {
				url, failure := serveSavedSection(cached, savedMode)
				if failure != "" {
					return end("failed", failure)
				}
				return nil, record{}, a.finishJob(ctx, s, j, map[string]string{"video": url}, 0)
			}
		} else {
			a.setJob(s, j, func() { j.CacheLookupReason = progressiveCacheLookupIneligible })
		}
	}
	a.setJob(s, j, func() { j.State, j.started = "running", time.Now() })
	a.startAhead(ctx, s, j)
	res, err := a.run.RunInto(ctx, sandbox.DalcyRead, a.folder, dst, dir, args...)
	switch {
	case ctx.Err() != nil:
		return stopped()
	case err != nil:
		return end("failed", err.Error())
	case res.ExitCode != 0:
		return end("failed", diagnostic(res))
	case a.jobProjectChanged(j):
		return a.changed(s, end, "while dalcy rendered it")
	}
	var out map[string]any
	files := map[string]string{}
	if err := json.Unmarshal(res.Stdout, &out); err != nil {
		return end("failed", "dalcy "+j.Kind+" printed an unexpected result")
	}
	var r record
	if rec != nil {
		inputs, ok := reportedInputs(res.Stdout)
		if !ok {
			return end("failed", tooOldDalcy)
		}
		if r, err = rec.finish(ctx, inputs, &a.hashes); err != nil {
			if ctx.Err() != nil {
				return stopped()
			}
			return end("discarded", err.Error())
		}
	}
	if j.Progressive {
		if rec == nil || !r.stillContext(ctx, a.folder, &a.hashes) || !a.holds(j.Revision) ||
			previousReadset != nil && !previousReadset.stillContext(ctx, a.folder, &a.hashes) {
			return end("failed", "project inputs changed while the preview segment was rendered")
		}
		files := slices.Clone(r.files)
		links := maps.Clone(r.links)
		if previousReadset != nil {
			if !maps.Equal(previousReadset.links, r.links) {
				return end("failed", "project links changed between preview segments")
			}
			files = append(files, previousReadset.files...)
		}
		slices.Sort(files)
		files = slices.Compact(files)
		digest, err := digestContext(ctx, a.folder, files, links, &a.hashes)
		if err != nil {
			return end("failed", "project inputs could not be checked after the preview segment")
		}
		combined := record{files: files, skip: r.skip, links: maps.Clone(links), digest: digest}
		if !combined.stillContext(ctx, a.folder, &a.hashes) || !a.holds(j.Revision) {
			return end("failed", "project inputs changed before the preview segment was ready")
		}
		progressiveReadset = combined
		a.mu.Lock()
		series := j.viewer.series
		if ctx.Err() != nil || j.viewer.cur != j || series == nil || series.revision != j.Revision ||
			series.token != j.Token {
			a.mu.Unlock()
			return stopped()
		}
		series.readset = &combined
		a.mu.Unlock()
	}
	renderKey, _ := out["key"].(string)
	var size int64
	for key, role := range roles[j.Kind] {
		file, _ := out[key].(string)
		if j.Progressive && key == "output" {
			virtualOut := filepath.Join(a.folder, dst)
			outRel, relErr := filepath.Rel(virtualOut, file)
			if relErr != nil || !filepath.IsAbs(file) || outRel == ".." || strings.HasPrefix(outRel, ".."+string(filepath.Separator)) {
				return end("failed", "dalcy wrote a preview outside "+dst+"/")
			}
			if settings, ok := a.progressiveCacheConfig(j); ok {
				physicalFile := filepath.Join(a.folder, j.dir, outRel)
				if err := a.saveProgressiveSegment(ctx, j, settings, progressiveReadset, physicalFile,
					renderKey); err != nil {
					if errors.Is(err, errProgressiveCacheSafety) {
						return end("failed", err.Error())
					}
					a.setJob(s, j, func() { j.CacheWarning = progressiveCacheWarning(err, progressiveCacheFullMessage) })
				} else {
					a.mu.Lock()
					j.CacheStored = true
					j.CacheMode = "full"
					a.mu.Unlock()
				}
				if !progressiveReadset.stillContext(ctx, a.folder, &a.hashes) || !a.holds(settings.Revision) {
					return end("failed", "project inputs changed while the preview segment was being saved")
				}
			}
		}
		if rangeCacheable && key == "output" {
			virtualOut := filepath.Join(a.folder, dst)
			outRel, relErr := filepath.Rel(virtualOut, file)
			if relErr != nil || !filepath.IsAbs(file) || outRel == ".." ||
				strings.HasPrefix(outRel, ".."+string(filepath.Separator)) {
				return end("failed", "dalcy wrote a preview outside "+dst+"/")
			}
			physicalFile := filepath.Join(a.folder, j.dir, outRel)
			err := a.saveProgressiveSegment(ctx, j, rangeSettings, r, physicalFile, renderKey)
			if err != nil {
				if errors.Is(err, errProgressiveCacheSafety) {
					return end("failed", err.Error())
				}
				a.setJob(s, j, func() { j.CacheWarning = progressiveCacheWarning(err, manualCacheFullMessage) })
			} else {
				a.mu.Lock()
				j.CacheStored = true
				j.CacheMode = "manual"
				j.CacheWarning = ""
				a.mu.Unlock()
			}
			if !r.stillContext(ctx, a.folder, &a.hashes) || !a.holds(j.Revision) {
				return end("failed", "project inputs changed while the preview range was being saved")
			}
		}
		url, n, err := a.artifact(s, dst, j, file)
		if err == nil && cacheable && key == "output" {
			virtualOut := filepath.Join(a.folder, dst)
			outRel, _ := filepath.Rel(virtualOut, file)
			physicalFile := filepath.Join(a.folder, j.dir, outRel)
			_ = a.saveDraftCache(ctx, j, args, r, physicalFile) // caching cannot make a completed preview fail
		}
		if err != nil {
			return end("failed", err.Error())
		}
		files[role], size = url, n
	}
	if !a.finishJob(ctx, s, j, files, size) {
		return nil, record{}, false
	}
	return res.Stdout, r, true
}

// joinReadsets returns the record of every file that x or y read, or false when the folder no longer gives both. A Full
// preview keeps it, so a section is refused once a file that any section before it read has changed.
func (a *App) joinReadsets(ctx context.Context, x, y record) (record, bool) {
	files := slices.Concat(x.files, y.files)
	slices.Sort(files)
	joined := record{files: slices.Compact(files), skip: y.skip, links: maps.Clone(y.links)}
	var err error
	if joined.digest, err = digestContext(ctx, a.folder, joined.files, joined.links, &a.hashes); err != nil {
		return record{}, false
	}
	for _, r := range []record{x, y, joined} { // after the digest, so it is of the bytes that x and y recorded
		if !r.stillContext(ctx, a.folder, &a.hashes) {
			return record{}, false
		}
	}
	return joined, true
}

// projectMediaReadset pins every source named by the loaded project before the first progressive segment starts.
func (a *App) projectMediaReadset(ctx context.Context, s *server.Session, j *Job) (record, error) {
	a.mu.Lock()
	p := a.projects[s]
	if p.State != "ready" || p.revision != j.Revision {
		a.mu.Unlock()
		return record{}, errors.New("the loaded project revision changed")
	}
	paths := make([]string, 0, len(p.Media))
	for _, source := range p.Media {
		if source.File == "" {
			continue
		}
		path := source.File
		if filepath.IsAbs(path) {
			rel, err := filepath.Rel(a.folder, path)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				a.mu.Unlock()
				return record{}, errors.New("a project source is outside its folder")
			}
			path = rel
		}
		path = filepath.Clean(path)
		if path == "." || path == ".." || filepath.IsAbs(path) || strings.HasPrefix(path, ".."+string(filepath.Separator)) {
			a.mu.Unlock()
			return record{}, errors.New("a project source has an unsafe path")
		}
		paths = append(paths, path)
	}
	a.mu.Unlock()
	slices.Sort(paths)
	paths = slices.Compact(paths)
	links, err := linkTable(a.folder, j.dir)
	if err != nil {
		return record{}, err
	}
	digest, err := digestContext(ctx, a.folder, paths, links, &a.hashes)
	if err != nil {
		return record{}, err
	}
	if !a.holds(j.Revision) {
		return record{}, errors.New("the project file changed while its sources were pinned")
	}
	return record{files: paths, skip: j.dir, links: links, digest: digest}, nil
}

// openSheet admits cached draft lookups while a sheet owns the queue. The returned function stops admission
// and drains the lookups before runJob releases the queue.
func (a *App) openSheet() func() {
	sheet := new(sync.WaitGroup)
	a.sheetMu.Lock()
	a.sheetLookups = sheet
	a.sheetMu.Unlock()
	return func() {
		a.sheetMu.Lock()
		a.sheetLookups = nil
		a.sheetMu.Unlock()
		sheet.Wait()
	}
}

func (a *App) joinSheet() *sync.WaitGroup {
	a.sheetMu.Lock()
	defer a.sheetMu.Unlock()
	if a.sheetLookups != nil {
		a.sheetLookups.Add(1)
	}
	return a.sheetLookups
}

func (a *App) finishJob(ctx context.Context, s *server.Session, j *Job, files map[string]string, size int64) bool {
	var old []string
	done := false
	a.setJob(s, j, func() {
		j.ended = time.Now()
		if ctx.Err() != nil {
			j.State, j.Error = stoppedJob(s)
			if j.viewer != nil && j.viewer.cur == j && j.viewer.stopRequested {
				j.State, j.Error = "stopped", "stopped by the user"
			}
			old = append(old, j.dir)
			markRetiring(j.viewer, old)
			return
		}
		j.State, j.Files, j.Size = "done", files, size
		done = true
		if v := j.viewer; v != nil {
			old = append(old, j.dir)
			if v.cur == j {
				old = nil
				prior := v.dirs[j.Kind]
				if j.Background {
					if v.pinned == nil || prior != v.pinned.dir {
						old = append(old, prior)
					}
				} else {
					old = append(old, prior)
					if v.pinned != nil {
						old = append(old, v.pinned.dir)
						v.pinned = nil
					}
				}
				v.dirs[j.Kind], v.done = j.dir, j
			}
		}
		markRetiring(j.viewer, old)
	})
	a.removeRetired(j.viewer, old)
	return done
}

func markRetiring(v *view, dirs []string) {
	if v == nil {
		return
	}
	if v.retiring == nil {
		v.retiring = map[string]struct{}{}
	}
	for _, dir := range dirs {
		if dir != "" {
			v.retiring[dir] = struct{}{}
		}
	}
}

func (a *App) removeRetired(v *view, dirs []string) {
	slices.Sort(dirs)
	for _, dir := range slices.Compact(dirs) {
		if dir == "" {
			continue
		}
		if err := a.remove(dir); err == nil && v != nil {
			a.mu.Lock()
			delete(v.retiring, dir)
			a.mu.Unlock()
		}
	}
}

func sameDisplayedDraft(job *Job, request displayedDraft, token int64, revision string) bool {
	return job != nil && job.Kind == "draft" && job.State == "done" && job.Files["video"] != "" &&
		job.Token == token && job.Token == request.Token && job.ID == request.ID && job.Revision == revision &&
		request.Revision == revision
}

func (a *App) displayedDraft(v *view, request *displayedDraft, token int64, revision string) *Job {
	if v == nil || request == nil || request.Revision != revision {
		return nil
	}
	if a.isAvailableDisplayedDraft(v, v.pinned, *request, token, revision) {
		return v.pinned
	}
	if a.isAvailableDisplayedDraft(v, v.done, *request, token, revision) {
		return v.done
	}
	return nil
}

func (a *App) isAvailableDisplayedDraft(v *view, job *Job, request displayedDraft, token int64, revision string) bool {
	if !sameDisplayedDraft(job, request, token, revision) {
		return false
	}
	if _, retiring := v.retiring[job.dir]; retiring || job.artifactPath == "" {
		return false
	}
	var info os.FileInfo
	err := a.inRoot(func(root *os.Root) (err error) {
		info, err = root.Stat(job.artifactPath)
		return err
	})
	return err == nil && info.Mode().IsRegular()
}

func stoppedJob(s *server.Session) (string, string) {
	if s.Context().Err() != nil {
		return "stopped", "the session ended"
	}
	return "superseded", "a newer request replaced it"
}

func (a *App) jobProjectChanged(j *Job) bool {
	return (j.Kind == "final" || j.Kind == "draft" || j.Kind == "still") && j.Revision != "" && !a.holds(j.Revision)
}

// holds reports whether the project file's bytes are those of revision.
func (a *App) holds(revision string) bool {
	var b []byte
	err := a.inRoot(func(r *os.Root) (err error) {
		b, _, err = readRegular(context.Background(), r, projectFile, 0)
		return err
	})
	return err == nil && projectRevision(b) == revision
}

// changed ends a final whose project changed (when says when) as failed, and checks the project again, so the page
// loads the new revision and Render video renders it.
func (a *App) changed(s *server.Session, end func(string, string) ([]byte, record, bool), when string) ([]byte,
	record, bool) {
	a.kickProject(s)
	return end("failed", "the project changed "+when+"; dalcy-ui is checking it again")
}

// reportedInputs returns the files that dalcy says it made a preview from. It reports false for a dalcy that does not
// say.
func reportedInputs(stdout []byte) ([]string, bool) {
	var out struct{ Inputs []string }
	err := json.Unmarshal(stdout, &out)
	return out.Inputs, err == nil && len(out.Inputs) > 0
}

// artifact registers a file dalcy wrote, which must be under out, the folder dalcy writes to, where the job's own
// folder was mounted: the file is the one in that folder. A final is registered as a download under the job's name,
// with its size; other files have size 0.
func (a *App) artifact(s *server.Session, out string, j *Job, file string) (string, int64, error) {
	rel, err := filepath.Rel(filepath.Join(a.folder, out), file)
	if err != nil || !filepath.IsAbs(file) || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", 0, errors.New("dalcy wrote a preview outside " + out + "/")
	}
	if j.Kind == "final" {
		return s.Download(filepath.Join(j.dir, rel), j.Name)
	}
	if j.Progressive && j.Kind == "draft" {
		var size int64
		if err := a.inRoot(func(root *os.Root) error {
			info, err := root.Stat(filepath.Join(j.dir, rel))
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return errors.New("the preview segment is not a regular file")
			}
			size = info.Size()
			return nil
		}); err != nil {
			return "", 0, err
		}
		if size < 1 || size > maxProgressiveSegmentBytes {
			return "", 0, fmt.Errorf("the preview segment is empty or exceeds the %d MiB limit",
				maxProgressiveSegmentBytes/(1<<20))
		}
	}
	url, err := s.Register(filepath.Join(j.dir, rel))
	if err == nil && j.Kind == "draft" {
		a.mu.Lock()
		j.artifactPath = filepath.Join(j.dir, rel)
		a.mu.Unlock()
	}
	return url, 0, err
}

// jobDir names a new folder for a job of the session, in the session's folder under .dalcy/ui/jobs/, which goes when
// the session ends. a.mu is held.
func (a *App) jobDir(s *server.Session) string {
	if a.jobDirs[s] == "" {
		root := appJobRoot + string(filepath.Separator) + rand.Text()
		a.jobDirs[s] = root
		a.cleanup.Add(1)
		context.AfterFunc(s.Context(), func() {
			defer a.cleanup.Done()
			leave, _ := a.enter(context.Background(), nil)
			defer leave()
			// Cache hits can materialize a job directory without the command queue.
			unlock, _ := lockDraftCache(context.Background(), a.folder)
			defer unlock()
			_ = a.remove(root)
		})
	}
	a.jobN++
	return fmt.Sprintf("%s/%d", a.jobDirs[s], a.jobN)
}

// remove removes the folders dirs ("" is none) with their files, and returns the first error.
func (a *App) remove(dirs ...string) (err error) {
	for _, d := range dirs {
		if d != "" {
			err = cmp.Or(err, a.inRoot(func(r *os.Root) error { return r.RemoveAll(d) }))
		}
	}
	return err
}

// viewPost takes a viewer request: a draft of the program around a frame, a still of it, dalcy's scopes of it, or a
// final render of the whole program (Render video, whose frame is ignored).
// Each request carries a seq. A viewer starts a job only for a seq higher than any it took, and answers a lower or
// equal one with no change, so the page can send a request again without starting it twice. A new job of a viewer
// supersedes the one before it, which stops before the new one starts.
func (a *App) viewPost(w http.ResponseWriter, r *http.Request, s *server.Session) {
	var req struct {
		Token         int64
		Seq           int64
		Kind          string
		Revision      string
		Frame         int
		SegmentFrames int `json:"segment_frames"`
		Progressive   bool
		Continuation  bool
		SeriesStart   bool
		Background    bool
		Displayed     *displayedDraft    `json:"displayed,omitempty"`
		Range         *exactPreviewRange `json:"range,omitempty"`
		ReuseSaved    bool               `json:"reuse_saved,omitempty"`
		Ahead         *exactPreviewRange `json:"ahead,omitempty"` // the section this request is followed by
		Alone         bool               // the user waits for the running section: nothing renders beside it
		Cancel        bool
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil ||
		(!req.Cancel && !req.Alone && (roles[req.Kind] == nil || req.Kind == "sheet")) || req.Cancel && req.Progressive ||
		req.SegmentFrames < 0 || req.SegmentFrames > 0 && !req.Progressive ||
		req.Continuation && (req.Kind != "draft" || req.Progressive || req.Cancel || req.SeriesStart) ||
		req.SeriesStart && (req.Kind != "draft" || !req.Progressive || req.Cancel) {
		http.Error(w, "a viewer request takes token, seq, kind (draft, still, scope or final), revision and frame", 400)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.current(w, s, req.Token) {
		return
	}
	if req.Alone {
		a.renderAloneLocked(s)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if req.Cancel {
		v, newer := a.take(s, "viewer", req.Token, req.Seq)
		if newer {
			a.renderAloneLocked(s)
			v.series = nil
			if v.cur != nil && (v.cur.State == "waiting" || v.cur.State == "running") {
				v.stopRequested = true
				if v.cancel != nil {
					v.cancel()
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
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
	fps := max(p.fps, 1)
	if req.ReuseSaved && req.Range == nil && !req.Progressive || req.Range != nil && (req.Kind != "draft" || req.Progressive || req.Continuation || req.Cancel ||
		req.Range.From < 0 || req.Range.To <= req.Range.From || req.Range.To > p.frames ||
		req.Range.To-req.Range.From > 5*fps || req.Frame < req.Range.From || req.Frame >= req.Range.To) {
		http.Error(w, "a saved manual preview range must contain the requested frame and be at most five seconds", 400)
		return
	}
	segmentFrames := req.SegmentFrames
	if segmentFrames == 0 {
		segmentFrames = 4 * fps
	}
	if req.Progressive && segmentFrames > 4*fps {
		http.Error(w, "a progressive preview segment cannot exceed four seconds", http.StatusBadRequest)
		return
	}
	if req.Background && (req.Kind != "draft" || req.Progressive || req.Continuation || req.Cancel ||
		req.Range == nil || !req.ReuseSaved || req.Displayed == nil || req.Displayed.Revision != req.Revision) {
		http.Error(w, "background previews must reuse a checked draft range", http.StatusBadRequest)
		return
	}
	if req.Ahead != nil && (!req.Background && !req.Progressive || req.Ahead.From < 0 || req.Ahead.To <= req.Ahead.From ||
		req.Ahead.To > p.frames || req.Ahead.To-req.Ahead.From > 5*fps) {
		http.Error(w, "only a background or Full preview names the section after it, of at most five seconds", 400)
		return
	}
	viewKind := cmp.Or(map[string]string{"scope": "scope", "final": "final"}[req.Kind], "viewer")
	var displayed *Job
	if req.Background {
		v := a.views[s][viewKind]
		displayed = a.displayedDraft(v, req.Displayed, req.Token, req.Revision)
		if displayed == nil {
			http.Error(w, "the displayed preview is no longer available for this revision", http.StatusConflict)
			return
		}
	} else if v := a.views[s][viewKind]; v != nil && v.pinned != nil && v.pinned.Revision != req.Revision {
		_ = a.remove(v.pinned.dir)
		v.pinned = nil
	}
	if req.Progressive {
		if req.Kind != "draft" {
			http.Error(w, "progressive segments must be draft requests", http.StatusBadRequest)
			return
		}
		if req.Frame != 0 && !req.SeriesStart {
			v := a.views[s]["viewer"]
			if v == nil || v.series == nil || v.series.revision != req.Revision ||
				v.series.token != req.Token || v.series.next != req.Frame {
				http.Error(w, "the next preview segment does not continue the active range", http.StatusConflict)
				return
			}
		}
	}
	if v := a.views[s][viewKind]; v != nil && (req.Token < v.token || req.Token == v.token && req.Seq <= v.seq) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	v, newer := a.take(s, viewKind, req.Token, req.Seq)
	if !newer {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if req.Background {
		if v.pinned != nil && v.pinned.dir != displayed.dir {
			_ = a.remove(v.pinned.dir)
		}
		v.pinned = displayed
	}
	if req.Progressive {
		end := min(req.Frame+segmentFrames, p.frames)
		var readset *record
		if req.Frame != 0 && !req.SeriesStart && v.series != nil {
			readset = v.series.readset
		}
		v.series = &previewSeries{revision: req.Revision, token: req.Token, next: end, readset: readset}
	} else if viewKind == "viewer" {
		v.series = nil
	}
	a.startViewLocked(s, v, req.Kind, req.Revision, req.Frame, req.Token, req.Seq, false, req.Progressive,
		req.Continuation, req.Range, req.ReuseSaved, req.Background)
	v.cur.ahead = req.Ahead
	w.WriteHeader(http.StatusNoContent)
}

// Preview queues a full draft for the active revision on behalf of the chat agent.
func (a *App) Preview(s *server.Session, revision string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.projects[s]
	if p.State != "ready" || p.revision != revision || p.frames < 1 {
		return errors.New("the requested project revision is not loaded")
	}
	if a.views[s] == nil {
		a.views[s] = map[string]*view{}
	}
	v := a.views[s]["viewer"]
	if v == nil {
		v = &view{dirs: map[string]string{}}
		a.views[s]["viewer"] = v
	}
	// A page that previews this revision already renders the whole of it, and another draft would stop that.
	if v.series != nil && v.series.revision == revision {
		return nil
	}
	v.series = nil
	a.startViewLocked(s, v, "draft", revision, 0, 0, -a.jobN-1, true, false, false, nil, false, false)
	return nil
}

// startViewLocked starts one viewer job. The caller holds a.mu.
func (a *App) startViewLocked(s *server.Session, v *view, kind, revision string, frame int, token, seq int64,
	fullDraft, progressive, continuation bool, exactRange *exactPreviewRange, reuseSavedRange, background bool) {
	p := a.projects[s]
	if v.cancel != nil {
		v.cancel()
	}
	ctx, cancel := context.WithCancel(s.Context())
	v.cancel = cancel
	v.stopRequested = false
	j := &Job{Token: token, ID: seq, Kind: kind, Revision: revision, From: frame, To: frame + 1, FPS: p.fps,
		ProgramFrames: p.frames, FullDraft: fullDraft,
		Progressive: progressive, Background: background, ReuseSavedRange: reuseSavedRange, viewer: v}
	args := []string{kind, "--at", fmt.Sprintf("%df", frame), "--json"}
	if kind == "draft" {
		j.From, j.To = 0, p.frames
		args = []string{"render", "--draft", "--json"}
		if progressive {
			fps := max(p.fps, 1)
			j.From, j.To = frame, min(frame+4*fps, p.frames)
			if v.series != nil && v.series.revision == revision && v.series.next > frame {
				j.To = v.series.next
			}
			args = append(args, "--range", fmt.Sprintf("%df-%df", j.From, j.To))
		} else if continuation {
			fps := max(p.fps, 1)
			j.From, j.To = frame, min(frame+4*fps, p.frames)
			args = append(args, "--range", fmt.Sprintf("%df-%df", j.From, j.To))
		} else if !fullDraft {
			// Browser previews cover one second before the requested frame and four seconds after it.
			fps := max(p.fps, 1)
			j.From, j.To = max(frame-fps, 0), min(frame+4*fps, p.frames)
			args = append(args, "--range", fmt.Sprintf("%df-%df", j.From, j.To))
		}
		if exactRange != nil {
			j.From, j.To = exactRange.From, exactRange.To
			args = draftRangeArgs(j.From, j.To)
		}
	}
	if kind == "final" { // the whole program, saved as <folder>-<date>.mp4
		j.From, j.To = 0, p.frames
		j.Name = filepath.Base(a.folder) + "-" + time.Now().Format("2006-01-02") + ".mp4"
		j.Revision, j.Length = p.revision, float64(p.frames)/float64(max(p.fps, 1))
		args = []string{"render", "-o", ".dalcy/preview/final.mp4", "--json"}
	}
	// A GET after this request's 204 must see the job even before the worker starts.
	a.registerJobLocked(s, j)
	v.cur = j
	a.work.Go(func() { // the newest request's job replaces the one of its kind before it
		defer func() {
			cancel()
			a.mu.Lock()
			if v.cur == j {
				v.cancel = nil
			}
			a.mu.Unlock()
		}()
		a.runJob(ctx, s, j, ".dalcy/preview", args...)
	})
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

// Final gives the saved name of the session's newest done final render, and false when there is none.
func (a *App) Final(s *server.Session) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if v := a.views[s]["final"]; v != nil && v.done != nil {
		return v.done.Name, true
	}
	return "", false
}

// OpenFinal opens the session's newest done final render through the folder's os.Root, as a regular file, with its
// saved name; the file is nil when there is none. It holds a.mu, so a newer render cannot remove the file first.
func (a *App) OpenFinal(s *server.Session) (f *os.File, name string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	v := a.views[s]["final"]
	if v == nil || v.done == nil {
		return nil, "", nil
	}
	err = a.inRoot(func(r *os.Root) (err error) {
		f, err = r.OpenFile(filepath.Join(v.dirs["final"], "final.mp4"), os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}
		if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
			_ = f.Close()
			f = nil
			return errors.New("the render is not a regular file")
		}
		return nil
	})
	return f, v.done.Name, err
}
