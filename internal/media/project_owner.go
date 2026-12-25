package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// projectTimes are the owner's times; tests shorten them.
type projectTimes struct {
	poll     time.Duration // between two looks at the project file
	settle   time.Duration // how long content must stay the same before it is checked
	hold     time.Duration // how long a problem must stay the same before it replaces a ready project
	reread   time.Duration // the longest time between two reads, for a save that keeps the stamp
	retry    time.Duration // before content whose check failed is checked again; doubles with each failure
	retryMax time.Duration
	limit    time.Duration // for one check; doubles each time the same content runs out of it
	limitMax time.Duration
}

var defaultProjectTimes = projectTimes{poll: 200 * time.Millisecond, settle: 50 * time.Millisecond, hold: time.Second,
	reread: 2 * time.Second, retry: 500 * time.Millisecond, retryMax: 30 * time.Second, limit: 5 * time.Minute,
	limitMax: time.Hour}

// projectOwner publishes one session's project. It is one goroutine, and all its fields but the channels are its own.
// It looks at the project file, has dalcy check a private copy of the bytes it read, and publishes an answer only in a
// turn that read the same bytes again. While the content has no good answer it is checked again and again, so the last
// save that stays in place and passes the check is shown in the end.
type projectOwner struct {
	app    *App
	s      *server.Session
	times  projectTimes
	kick   chan struct{}      // asks for a full look
	commit chan projectCommit // edits the app wrote

	file  watchedFile
	since time.Time // when the file's content was first seen
	torn  bool      // the last look met a file that was being written
	hist  watchedFile
	off   watchedFile // the turned-off edits

	// These belong to the file's content and are cleared when it changes.
	answer *checkAnswer // a good one
	fails  int
	err    string // of the last failed check
	next   time.Time
	limit  time.Duration

	run   *checkRun
	shown shownProject
}

// projectCommit is an edit the app checked and wrote. The owner closes done once it has dealt with it.
type projectCommit struct {
	revision string
	answer   checkAnswer
	done     chan struct{}
}

type checkRun struct {
	key     string // the content's
	limit   time.Duration
	cancel  context.CancelFunc
	stopped bool // the owner cancelled it, so its whole result is dropped
	done    chan checkAnswer
}

// shownProject is what was last published: the state, the key of the file it is of, the error, and the keys of the
// history its applied edits came from and of the turned-off edits.
type shownProject struct{ state, key, err, hist, off string }

// ownProject registers the session's owner and starts it.
func (a *App) ownProject(s *server.Session) {
	// An undo that an earlier dalcy-ui did not finish is settled before any session can change the project. After an
	// error the next change tries again and reports it.
	a.settled.Do(func() { _ = a.inRoot(settleHistory) })
	o := &projectOwner{app: a, s: s, times: a.times, kick: make(chan struct{}, 1), commit: make(chan projectCommit),
		file: watchedFile{name: projectFile}, hist: watchedFile{name: appliedFile},
		off: watchedFile{name: offFile}, limit: a.times.limit}
	a.mu.Lock()
	a.owners[s] = o
	a.mu.Unlock()
	a.cleanup.Go(func() {
		o.loop()
		a.mu.Lock()
		delete(a.owners, s)
		a.mu.Unlock()
	})
}

func (a *App) owner(s *server.Session) *projectOwner {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.owners[s]
}

// kickProject asks the session's owner to look at the project file now.
func (a *App) kickProject(s *server.Session) {
	if o := a.owner(s); o != nil {
		select {
		case o.kick <- struct{}{}:
		default: // a look is due already
		}
	}
}

// commitProject gives the owner an edit that was checked and written, and returns once the owner has dealt with it: it
// publishes the edit if the project file still holds it.
func (o *projectOwner) commitProject(revision string, answer checkAnswer) {
	c := projectCommit{revision: revision, answer: answer, done: make(chan struct{})}
	select {
	case o.commit <- c:
	case <-o.s.Context().Done():
		return
	}
	select {
	case <-c.done:
	case <-o.s.Context().Done():
	}
}

func (o *projectOwner) loop() {
	ctx := o.s.Context()
	force := true
	for {
		if ctx.Err() == nil {
			o.turn(force, nil, "")
		}
		var results chan checkAnswer
		if o.run != nil {
			results = o.run.done
		}
		force = true
		select {
		case <-ctx.Done():
		case <-time.After(o.wait()):
			force = false
		case <-o.kick:
		case c := <-o.commit:
			o.turn(true, &c.answer, snapshot{state: fileRead, sum: c.revision}.key())
			close(c.done)
			force = false
		case answer := <-results:
			run := o.run
			o.run = nil
			if ctx.Err() == nil && !run.stopped {
				if answer.late {
					answer.err = fmt.Sprintf("dalcy check did not finish within %g minutes", run.limit.Minutes())
				}
				o.turn(true, &answer, run.key)
			}
			force = false
		}
		if ctx.Err() != nil {
			if o.run != nil {
				o.run.cancel()
				<-o.run.done
			}
			return
		}
	}
}

// wait is the time to the next look. Every other time is compared with the clock in a turn, so none sets a timer.
func (o *projectOwner) wait() time.Duration {
	if o.torn || o.file.now.state == fileRead && o.answer == nil && time.Since(o.since) < o.times.settle {
		return min(o.times.settle, o.times.poll)
	}
	return o.times.poll
}

// turn looks at the project, takes the answer (if any) for the content with the given key, and acts. It starts a check
// or publishes only after it read the file, and only for the bytes it read.
func (o *projectOwner) turn(force bool, answer *checkAnswer, key string) {
	read := o.look(force)
	if answer != nil {
		o.take(*answer, key)
	}
	for o.s.Context().Err() == nil && !o.torn {
		step := o.decide()
		if step == nil {
			return
		}
		if !read {
			read = o.look(true)
			continue
		}
		step()
	}
}

// look reads the files if it must and reports whether it did.
func (o *projectOwner) look(force bool) bool {
	ctx, root := o.s.Context(), o.s.Root()
	next, read, ok := o.file.look(ctx, root, force, o.times.reread)
	if !ok { // a file that was replaced just now is whole at the second try
		next, read, ok = o.file.look(ctx, root, true, o.times.reread)
	}
	// The history is read after the project, since an edit writes it first.
	hist, histRead, histOK := o.hist.look(ctx, root, force, o.times.reread)
	off, offRead, offOK := o.off.look(ctx, root, force, o.times.reread)
	if ctx.Err() != nil {
		return read
	}
	if histOK {
		o.hist.now = hist
		if histRead {
			o.hist.readAt = time.Now()
		}
	}
	if offOK {
		o.off.now = off
		if offRead {
			o.off.readAt = time.Now()
		}
	}
	// This comes last, so that it is as near as possible to what the turn does.
	if err := sameFolder(o.app.folder, root); err != nil {
		next, read, ok = snapshot{state: fileUnreadable, msg: err.Error()}, true, true
	}
	if o.torn = !ok; o.torn {
		o.file.now.stamp = fileStamp{}
		return read
	}
	if next.key() != o.file.now.key() {
		o.since = time.Now()
		o.answer, o.fails, o.err, o.next, o.limit = nil, 0, "", time.Time{}, o.times.limit
		if o.run != nil && !o.run.stopped {
			o.run.stopped = true
			o.run.cancel()
		}
	}
	if read {
		o.file.readAt = time.Now()
	}
	o.file.now = next
	return read
}

// sameFolder checks that the folder's path still leads to the folder the session opened.
func sameFolder(folder string, root *os.Root) error {
	opened, err := root.Stat(".")
	if err != nil {
		return err
	}
	if named, err := os.Stat(folder); err != nil || !os.SameFile(opened, named) {
		return errors.New("the project folder was moved or replaced; open the project again")
	}
	return nil
}

// take keeps an answer if it is for the content the file holds.
func (o *projectOwner) take(answer checkAnswer, key string) {
	switch {
	case o.torn || key != o.file.now.key():
	case answer.err == "":
		o.answer = &answer
	default:
		delay := o.times.retryMax
		if o.fails < 16 {
			delay = min(o.times.retry<<o.fails, delay)
		}
		o.fails++
		o.err, o.next = answer.err, time.Now().Add(delay)
		if answer.late {
			o.limit = min(o.limit*2, o.times.limitMax)
		}
	}
}

// decide returns what to do now, or nil.
func (o *projectOwner) decide() func() {
	key, age := o.file.now.key(), time.Since(o.since)
	held := o.shown.state == "ready" && age < o.times.hold
	switch {
	case o.shown.key == key && o.shown.state == "ready":
		if o.shown.hist != o.hist.now.key() || o.shown.off != o.off.now.key() {
			return o.showLists
		}
	case o.shown.key == key && o.file.now.state != fileRead:
	case o.answer != nil:
		return o.showProject
	case o.file.now.state != fileRead:
		if !held {
			return o.showState
		}
	case o.fails > 0 && !held && (o.shown.key != key || o.shown.err != o.err):
		return func() { o.show(Project{State: "error", Error: o.err}) }
	case o.run == nil && age >= o.times.settle && !time.Now().Before(o.next):
		return o.check
	}
	return nil
}

func (o *projectOwner) check() {
	ctx, cancel := context.WithTimeoutCause(o.s.Context(), o.limit, errCheckTime)
	run := &checkRun{key: o.file.now.key(), limit: o.limit, cancel: cancel, done: make(chan checkAnswer, 1)}
	o.run = run
	data := o.file.now.data
	o.app.cleanup.Go(func() {
		defer cancel()
		run.done <- o.app.checkCopy(ctx, o.s, data)
	})
}

func (o *projectOwner) showProject() {
	o.show(o.app.project(o.s, *o.answer, o.file.now.data, o.hist.now, o.off.now))
}

func (o *projectOwner) showState() {
	if o.file.now.state == fileAbsent {
		o.show(Project{State: "none"})
		return
	}
	o.show(Project{State: "error", Error: o.file.now.msg})
}

// showLists publishes the shown project again when the history now gives it other applied edits, as an apply in
// another session can, or the turned-off edits changed.
func (o *projectOwner) showLists() {
	o.app.mu.Lock()
	p := o.app.projects[o.s]
	o.app.mu.Unlock()
	was := p
	p.setApplied(o.hist.now)
	o.app.setOff(&p, o.file.now.data, o.off.now)
	if p.sameApplied(was) && p.sameOff(was) {
		o.shown.hist, o.shown.off = o.hist.now.key(), o.off.now.key()
		return
	}
	o.show(p)
}

func (o *projectOwner) show(p Project) {
	o.shown = shownProject{state: p.State, key: o.file.now.key(), err: p.Error, hist: o.hist.now.key(),
		off: o.off.now.key()}
	o.app.publishProject(o.s, p)
}
