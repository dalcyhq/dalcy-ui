package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

const (
	aheadCheck = 250 * time.Millisecond // how often a render ahead, or one that waits to start, looks for room on the machine
	aheadPause = 10 * time.Second       // how long none starts after one had to stop for lack of room
)

// spareRunner runs a dalcy command as RunInto does, at the lowest processor priority. Only an app whose Runner is one
// renders a section ahead.
type spareRunner interface {
	RunSpare(ctx context.Context, p sandbox.Profile, folder, out string, into *os.File, args ...string) (sandbox.Result,
		error)
}

// aheadRender renders the section after the one a background or Full preview job renders, while the machine has room
// for both. It saves the section for the page's next request and shows nothing itself. It runs beside the job that holds
// the folder's queue: App.enter stops it for any work but the job of its own section, which takes it over.
type aheadRender struct {
	session  *server.Session
	owner    *Job // the job it renders beside
	revision string
	from, to int
	cancel   context.CancelFunc
	done     chan struct{} // closed when no process of the render is left
}

// serves reports whether j is the background or Full preview job of the section r renders.
func (r *aheadRender) serves(j *Job) bool {
	return j != nil && (j.Background || j.Progressive) && j.viewer != nil && r.revision == j.Revision &&
		r.from == j.From && r.to == j.To
}

// enter waits for the folder's queue on behalf of j, or of other work when j is nil. It stops a render ahead that is
// not of j's section and returns once that render is gone. leave frees the queue.
func (a *App) enter(ctx context.Context, j *Job) (leave func(), err error) {
	a.mu.Lock()
	a.entering++ // from here on no render ahead starts
	a.stopAheadLocked(j)
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.entering--
		a.mu.Unlock()
	}()
	select {
	case a.queue <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	a.mu.Lock()
	r := a.stopAheadLocked(j)
	a.mu.Unlock()
	if r != nil {
		<-r.done
	}
	return func() { <-a.queue }, nil
}

// stopAheadLocked cancels the render ahead unless it is of j's section, and returns the one it cancelled. a.mu is held.
func (a *App) stopAheadLocked(j *Job) *aheadRender {
	r := a.ahead
	if r == nil || r.serves(j) {
		return nil
	}
	r.cancel()
	return r
}

// renderAloneLocked stops the session's render ahead and keeps its running job from starting one. a.mu is held.
func (a *App) renderAloneLocked(s *server.Session) {
	if v := a.views[s]["viewer"]; v != nil && v.cur != nil {
		v.cur.ahead = nil
	}
	if a.ahead != nil && a.ahead.session == s {
		a.ahead.cancel()
	}
}

// dropAhead stops the render ahead that j started and keeps j from starting one.
func (a *App) dropAhead(j *Job) {
	a.mu.Lock()
	defer a.mu.Unlock()
	j.ahead = nil
	if a.ahead != nil && a.ahead.owner == j {
		a.ahead.cancel()
	}
}

// joinAhead takes over the running render ahead of j's section, if there is one, and waits for it, so the section is
// then a saved one unless the render had to stop. j holds the folder's queue.
func (a *App) joinAhead(ctx context.Context, s *server.Session, j *Job) {
	a.mu.Lock()
	r := a.ahead
	if r == nil || !r.serves(j) {
		a.mu.Unlock()
		return
	}
	a.ahead = nil // j's now, so another may start beside it
	a.mu.Unlock()
	a.setJob(s, j, func() { j.State, j.started = "running", time.Now() })
	a.startAhead(ctx, s, j)
	select {
	case <-r.done:
	case <-ctx.Done():
		r.cancel()
		<-r.done
	}
}

// startAhead renders the section that follows j's, which j's request names, beside j once the machine has room for it. It
// looks for room as long as j runs, since other work or a slow moment can take the room just when j starts. j holds the
// folder's queue and is running.
func (a *App) startAhead(ctx context.Context, s *server.Session, j *Job) {
	run, ok := a.run.(spareRunner)
	a.mu.Lock()
	wanted := ok && j.ahead != nil
	a.mu.Unlock()
	if !wanted {
		return
	}
	a.work.Go(func() {
		for {
			room := a.machine.canStart(ctx)
			a.mu.Lock()
			// j may have ended, or may have been told to run alone, while the machine was measured.
			if ctx.Err() != nil || j.State != "running" || j.ahead == nil {
				a.mu.Unlock()
				return
			}
			if room && a.ahead == nil && a.entering == 0 && time.Since(a.aheadStopped) >= aheadPause {
				break // a.mu stays held
			}
			a.mu.Unlock()
			select {
			case <-time.After(aheadCheck):
			case <-ctx.Done():
				return
			}
		}
		// Progressive saves the section as the one the page asks for next: a Full preview's or a background one.
		next := &Job{Kind: "draft", Progressive: j.Progressive, Revision: j.Revision, From: j.ahead.From, To: j.ahead.To,
			FPS: j.FPS, ProgramFrames: j.ProgramFrames, dir: a.jobDir(s)}
		j.ahead = nil
		renderCtx, cancel := context.WithCancel(s.Context())
		r := &aheadRender{session: s, owner: j, revision: next.Revision, from: next.From, to: next.To, cancel: cancel,
			done: make(chan struct{})}
		a.ahead = r
		a.mu.Unlock()
		a.work.Go(func() { a.watchAhead(renderCtx, r) })
		_ = a.renderAhead(renderCtx, run, next) // the page's own request for the section renders it again and says why
		cancel()
		_ = a.remove(next.dir)
		a.mu.Lock()
		if a.ahead == r {
			a.ahead = nil
		}
		a.mu.Unlock()
		close(r.done)
	})
}

// watchAhead stops r when the machine has no room for it twice in a row. At its low priority r would then hardly go on,
// so a background job that took it over is faster rendering the section itself.
func (a *App) watchAhead(ctx context.Context, r *aheadRender) {
	tick := time.NewTicker(aheadCheck)
	defer tick.Stop()
	for short := 0; ; {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if a.machine.mayStay() {
			short = 0
			continue
		}
		if short++; short < 2 {
			continue
		}
		a.mu.Lock()
		a.aheadStopped = time.Now()
		a.mu.Unlock()
		r.cancel()
		return
	}
}

// renderAhead renders j's section under the read-set recorder and saves it, with the checks runJob makes.
func (a *App) renderAhead(ctx context.Context, run spareRunner, j *Job) error {
	settings, ok := a.progressiveCacheConfig(j)
	if !ok {
		return errors.New("the section cannot be saved")
	}
	var dir *os.File
	if err := a.inRoot(func(r *os.Root) (err error) {
		if err = r.MkdirAll(j.dir, 0o700); err == nil { // made before the watches, which skip it
			dir, err = r.Open(j.dir)
		}
		return err
	}); err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	rec, err := watch(a.folder, j.dir)
	if err != nil {
		return err
	}
	defer rec.close()
	if !a.holds(j.Revision) {
		return errors.New("the project changed")
	}
	const out = ".dalcy/preview"
	res, err := run.RunSpare(ctx, sandbox.DalcyRead, a.folder, out, dir, draftRangeArgs(j.From, j.To)...)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("dalcy: %s", diagnostic(res))
	}
	var printed struct{ Output, Key string }
	if err := json.Unmarshal(res.Stdout, &printed); err != nil {
		return err
	}
	inputs, ok := reportedInputs(res.Stdout)
	if !ok {
		return errors.New(tooOldDalcy)
	}
	readset, err := rec.finish(ctx, inputs, &a.hashes)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(filepath.Join(a.folder, out), printed.Output)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("dalcy wrote a preview outside %s/", out)
	}
	return a.saveProgressiveSegment(ctx, j, settings, readset, filepath.Join(a.folder, j.dir, rel), printed.Key)
}

// draftRangeArgs are dalcy's arguments for a draft of the frames [from, to).
func draftRangeArgs(from, to int) []string {
	return []string{"render", "--draft", "--range", fmt.Sprintf("%df-%df", from, to), "--json"}
}
