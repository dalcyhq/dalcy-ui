package media

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// Card is a plan as the drawer shows it (design section 3.4): dalcy's plan of a user action or of the agent's
// propose_plan, its steps and YAML diff, a still before and after it at one program frame, a draft on request, and
// where Apply stands. The server keeps each card for the session that made it.
type Card struct {
	Key       int64           `json:"key"`    // the server's number for the card, also its ops file's
	Origin    string          `json:"origin"` // agent or user
	Name      string          `json:"name"`
	Plan      string          `json:"plan,omitempty"` // dalcy's plan ID
	Base      string          `json:"base"`
	Candidate string          `json:"candidate,omitempty"`
	Frames    int             `json:"frames,omitempty"`  // the candidate's program length
	Steps     json.RawMessage `json:"steps,omitempty"`   // dalcy's steps, each with frames before and after
	Project   []string        `json:"project,omitempty"` // the project file at base and at candidate; the page diffs them
	Frame     int             `json:"frame"`             // the program frame of the stills
	Before    string          `json:"before,omitempty"`  // artifact URLs
	After     string          `json:"after,omitempty"`
	Draft     string          `json:"draft,omitempty"`
	Gen       int64           `json:"gen"` // the preview generation the stills and the draft are of
	// State is making, previewing, ready (Apply may run), discarded (the preview was thrown away), changed (files
	// changed since the preview), applying, applied, stale (the project changed) or failed.
	State string `json:"state"`
	Note  string `json:"note,omitempty"`

	records []record // what each preview of the card read; Apply needs every one to still hold
	next    int64    // the generation of the newest preview asked for: only it may replace the one shown
}

// dir names where the card keeps a file it shows: by the card, its plan (dalcy's ID of the ops and the base
// revision), the preview generation and the side (before, after or draft; "" is the generation's folder), so no other
// card, generation or side shares it.
func (c *Card) dir(gen int64, side string) string {
	return filepath.Join(fmt.Sprintf(".dalcy/ui/cards/%d/%s-%d", c.Key, c.Plan, gen), side)
}

// cardList is the session's cards; rev grows with every change, as for jobs.
type cardList struct {
	Rev   int64  `json:"rev"`
	Cards []Card `json:"cards"`
}

// opFields are the fields dalcy's ops take; planID is the form of dalcy's plan IDs.
var (
	opFields = map[string]struct{}{"op": {}, "id": {}, "from": {}, "to": {}, "effects": {}, "rect": {}}
	planID   = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
)

// setCards changes the session's cards under the lock and sends them.
func (a *App) setCards(s *server.Session, change func()) {
	a.mu.Lock()
	change()
	a.planRev[s]++
	list := a.cardsLocked(s)
	a.mu.Unlock()
	_ = s.Publish("plans", list)
}

// cardsLocked returns the session's cards. a.mu is held.
func (a *App) cardsLocked(s *server.Session) cardList {
	out := []Card{}
	for _, c := range a.plans[s] {
		out = append(out, *c)
	}
	return cardList{a.planRev[s], out}
}

// card finds a card of the session. a.mu is held.
func (a *App) card(s *server.Session, key int64) *Card {
	for _, c := range a.plans[s] {
		if c.Key == key {
			return c
		}
	}
	return nil
}

// newCard checks a plan before dalcy runs and adds its card: the ops take only dalcy's op fields, and the revision
// must be the live one. It returns the card, or the HTTP status and reason it refused.
func (a *App) newCard(s *server.Session, origin, name, revision string, ops []json.RawMessage, frame int) (*Card,
	int, string) {
	if len(ops) == 0 || len(ops) > 50 || name == "" || len(name) > 200 {
		return nil, http.StatusBadRequest, "a plan takes a name and 1 to 50 ops"
	}
	for _, op := range ops {
		var m map[string]json.RawMessage
		var kind string
		if json.Unmarshal(op, &m) != nil || json.Unmarshal(m["op"], &kind) != nil ||
			kind != "range.cut" && kind != "layer.add" {
			return nil, http.StatusBadRequest, "each op is a range.cut or a layer.add"
		}
		for k := range m {
			if _, ok := opFields[k]; !ok {
				return nil, http.StatusBadRequest, "an op takes only op, id, from, to, effects and rect, not " + k
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.projects[s]; p.State != "ready" || p.revision != revision {
		return nil, http.StatusConflict, "the project changed; call get_project"
	}
	a.planN++
	c := &Card{Key: a.planN, Origin: origin, Name: name, Base: revision, Frame: max(frame, 0), State: "making"}
	a.plans[s] = append(a.plans[s], c)
	a.planRev[s]++
	return c, 0, ""
}

// makePlan writes the card's ops to .dalcy/ui/ops/<key>.json, runs `dalcy edit plan` on them, and then previews the
// plan. It returns dalcy's plan JSON, or why there is no plan.
func (a *App) makePlan(s *server.Session, c *Card, ops []json.RawMessage) ([]byte, error) {
	fail := func(state, note string) ([]byte, error) {
		a.setCards(s, func() { c.State, c.Note = state, note })
		return nil, errors.New(note)
	}
	file := fmt.Sprintf(".dalcy/ui/ops/%d.json", c.Key)
	b, _ := json.Marshal(ops) // checked ops always marshal
	if err := a.write(file, b); err != nil {
		return fail("failed", err.Error())
	}
	res, err := a.run.Run(s.Context(), sandbox.DalcyRead, a.folder, "edit", "plan", "--base", c.Base, "--ops", file,
		"--json")
	if err != nil {
		return fail("failed", err.Error())
	}
	var out struct {
		Plan      string
		Candidate string `json:"candidate_revision"`
		Frames    int
		Steps     json.RawMessage
	}
	_ = json.Unmarshal(res.Stdout, &out)
	switch {
	case stale(res):
		return fail("stale", "the project changed; rebuild this plan")
	case res.ExitCode != 0:
		return fail("failed", diagnostic(res))
	case !planID.MatchString(out.Plan) || out.Candidate == "":
		return fail("failed", "dalcy edit plan printed an unexpected result")
	}
	texts, err := a.texts(projectFile, ".dalcy/plans/"+out.Plan+"/"+projectFile)
	if err != nil {
		return fail("failed", err.Error())
	}
	a.setCards(s, func() {
		c.Plan, c.Candidate, c.Frames, c.Steps, c.Project, c.State = out.Plan, out.Candidate, out.Frames, out.Steps,
			texts, "previewing"
	})
	a.work.Go(func() { a.preview(s, c, "still") })
	return res.Stdout, nil
}

// write writes a file of the folder, making its folder first.
func (a *App) write(file string, b []byte) error {
	return a.inRoot(func(r *os.Root) error {
		if err := r.MkdirAll(file[:strings.LastIndex(file, "/")], 0o700); err != nil {
			return err
		}
		return r.WriteFile(file, b, 0o600)
	})
}

// texts reads two files of the folder.
func (a *App) texts(from, to string) ([]string, error) {
	var x, y []byte
	err := a.inRoot(func(r *os.Root) error {
		var err error
		if x, err = r.ReadFile(from); err == nil {
			y, err = r.ReadFile(to)
		}
		return err
	})
	return []string{string(x), string(y)}, err
}

// preview makes the card's still (the live project's and the plan's, at the card's frame) or the plan's draft
// around that frame. The plan's job runs under the read-set recorder; a still preview starts a new generation of the
// card, with its own record set, and a draft adds to the generation shown.
func (a *App) preview(s *server.Session, c *Card, kind string) {
	a.mu.Lock()
	if kind == "still" {
		c.next++
	}
	plan, f, frames, fps, gen := c.Plan, c.Frame, c.Frames, max(a.projects[s].fps, 1), c.next
	a.mu.Unlock()
	f = min(f, frames-1)
	before := &Job{Kind: "still", From: f, To: f + 1, keep: c.dir(gen, "before")}
	j := &Job{Kind: kind, Plan: plan, From: f, To: f + 1, keep: c.dir(gen, "after")}
	args := []string{"still", "--plan", plan, "--at", fmt.Sprintf("%df", f), "--json"}
	ok := true
	if kind == "draft" { // from one second before the frame to four after it, as the viewer's drafts
		j.From, j.To, j.keep = max(f-fps, 0), min(f+4*fps, frames), c.dir(gen, "draft")
		args = []string{"render", "--plan", plan, "--range", fmt.Sprintf("%df-%df", j.From, j.To), "--draft", "--json"}
	} else {
		_, _, ok = a.runJob(s.Context(), s, before, "", "still", "--at", fmt.Sprintf("%df", c.Frame), "--json")
	}
	var rec record
	if ok {
		_, rec, ok = a.runJob(s.Context(), s, j, ".dalcy/plans/"+plan+"/preview", args...)
	}
	var drop string
	a.setCards(s, func() { drop = c.settle(gen, kind, before, j, rec, ok) })
	if drop != "" {
		_ = a.inRoot(func(r *os.Root) error { return r.RemoveAll(drop) })
	}
}

// settle is the one place a finished preview changes what the card shows, under the lock. It returns the folder
// whose files go with that change: the generation a new still replaced, or the preview's own files when the card
// does not show them (a failed or outdated still's whole generation, a failed or outdated draft's folder). A failed
// draft leaves the stills and the record set as they were.
func (c *Card) settle(gen int64, kind string, before, j *Job, rec record, ok bool) string {
	own := map[bool]string{true: j.keep, false: c.dir(gen, "")}[kind == "draft"]
	switch {
	case gen != c.next: // a newer preview was asked for: only it may replace the one shown
	case ok && kind == "draft":
		c.records, c.Draft, c.State, c.Note = append(c.records, rec), j.Files["video"], "ready", ""
		return ""
	case ok: // the new record set replaces the old one whole; the old draft goes with its generation
		c.records, c.Before, c.After, c.Draft, c.State, c.Note = []record{rec}, before.Files["image"],
			j.Files["image"], "", "ready", ""
		own, c.Gen = c.dir(c.Gen, ""), gen
	case before.State == "failed":
		c.State, c.Note = "failed", "the live still failed: "+before.Error
	case j.State == "discarded":
		c.State, c.Note = "discarded", "the preview was thrown away: "+j.Error
	default:
		c.State, c.Note = "failed", "the preview failed: "+j.Error
	}
	return own
}

// apply runs Apply for the card: the candidate must be the one the card showed, and every preview's read set and
// the folder's link table must still give the recorded digest. Then `dalcy edit apply` runs in dalcy-write. It
// returns the HTTP status and, when it refused, the reason the card also shows.
func (a *App) apply(s *server.Session, c *Card, candidate string) (int, string) {
	a.mu.Lock()
	switch {
	case c.Candidate == "" || c.Candidate != candidate:
		a.mu.Unlock()
		return http.StatusConflict, "the card shows another candidate"
	case c.State != "ready" && c.State != "changed":
		a.mu.Unlock()
		return http.StatusConflict, "this plan is " + c.State
	}
	c.State, c.Note = "applying", ""
	recs := c.records
	a.planRev[s]++
	a.mu.Unlock()
	end := func(code int, state, note string) (int, string) {
		a.setCards(s, func() { c.State, c.Note = state, note })
		return code, note
	}
	a.queue <- struct{}{} // no preview writes while the digest is checked and dalcy applies
	defer func() { <-a.queue }()
	ok := len(recs) > 0
	for _, rec := range recs {
		ok = ok && rec.still(a.folder, &a.hashes)
	}
	if !ok {
		return end(http.StatusConflict, "changed", "files changed since this preview")
	}
	res, err := a.run.Run(s.Context(), sandbox.DalcyWrite, a.folder, "edit", "apply", "--plan", c.Plan, "--json")
	if err != nil {
		return end(http.StatusInternalServerError, "failed", err.Error())
	}
	var out struct{ Status string }
	_ = json.Unmarshal(res.Stdout, &out)
	switch {
	case res.ExitCode == 0 && (out.Status == "applied" || out.Status == "already_applied"):
		a.work.Go(func() { a.load(s) })
		return end(http.StatusNoContent, "applied", "")
	case stale(res):
		return end(http.StatusConflict, "stale", "the project changed; rebuild this plan")
	}
	return end(http.StatusConflict, "failed", diagnostic(res))
}

// stale reports whether dalcy refused because the project is no longer at the plan's base.
func stale(res sandbox.Result) bool {
	var out struct{ Diagnostics []struct{ Code string } }
	for _, b := range [][]byte{res.Stderr, res.Stdout} {
		if json.Unmarshal(b, &out) == nil && len(out.Diagnostics) > 0 {
			return out.Diagnostics[0].Code == "stale_base"
		}
	}
	return false
}

// ProposePlan is the agent's propose_plan: the same plan as a user action, named as Claude's. It returns dalcy's
// plan JSON, or the reason there is none.
func (a *App) ProposePlan(s *server.Session, revision string, ops []json.RawMessage) ([]byte, error) {
	a.mu.Lock()
	frame := 0
	if sel := a.sels[s]; sel != nil {
		frame = sel.Playhead
	}
	a.mu.Unlock()
	c, _, msg := a.newCard(s, "agent", "Claude's plan", revision, ops, frame)
	if c == nil {
		return nil, errors.New(msg)
	}
	a.setCards(s, func() {})
	return a.makePlan(s, c, ops)
}

// planPost takes the page's requests for cards: a new plan of a user action, a preview, Apply and Discard. Each kind
// has its own seq, and a request at or below the newest one taken is answered with no change.
func (a *App) planPost(w http.ResponseWriter, r *http.Request, s *server.Session, kind string) {
	var req struct {
		Token, Seq, Key int64
		Name, Revision  string
		Candidate, What string // What: still or draft, for a preview
		Frame           int
		Ops             []json.RawMessage
	}
	if json.NewDecoder(r.Body).Decode(&req) != nil {
		http.Error(w, "a plan request takes token and seq", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	if !a.current(w, s, req.Token) {
		a.mu.Unlock()
		return
	}
	c := a.card(s, req.Key)
	_, newer := a.take(s, kind, req.Token, req.Seq)
	a.mu.Unlock()
	code, msg := http.StatusNoContent, ""
	switch {
	case !newer: // a resend: its outcome is already on the card
	case kind == "plan":
		var c *Card
		if c, code, msg = a.newCard(s, "user", req.Name, req.Revision, req.Ops, req.Frame); c != nil {
			code = http.StatusNoContent
			a.setCards(s, func() {})
			a.work.Go(func() { _, _ = a.makePlan(s, c, req.Ops) })
		}
	case c == nil:
		code, msg = http.StatusNotFound, "this session made no such plan"
	case kind == "apply":
		code, msg = a.apply(s, c, req.Candidate)
	case kind == "preview":
		code, msg = a.previewAgain(s, c, req.What)
	case kind == "discard":
		code, msg = a.discard(s, c)
	}
	if code != http.StatusNoContent {
		http.Error(w, msg, code)
		return
	}
	w.WriteHeader(code)
}

// previewAgain starts a preview of a card that has a plan and is not applying or applied.
func (a *App) previewAgain(s *server.Session, c *Card, what string) (int, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case what != "still" && what != "draft":
		return http.StatusBadRequest, "a preview is a still or a draft"
	case c.Plan == "" || c.State == "making" || c.State == "previewing" || c.State == "applying" ||
		c.State == "applied" || c.State == "stale":
		return http.StatusConflict, "this plan cannot be previewed now"
	}
	c.State = "previewing"
	a.planRev[s]++
	a.work.Go(func() {
		a.setCards(s, func() {})
		a.preview(s, c, what)
	})
	return http.StatusNoContent, ""
}

// discard drops a card that no job is working for, with its preview folders, and its plan's directory unless
// another card of any session has the same plan or is still making one. The lock is held while the folders go, so
// no new card starts its plan in between.
func (a *App) discard(s *server.Session, c *Card) (int, string) {
	a.mu.Lock()
	if c.State == "making" || c.State == "previewing" || c.State == "applying" {
		a.mu.Unlock()
		return http.StatusConflict, "this plan is " + c.State
	}
	dirs, shared := []string{fmt.Sprintf(".dalcy/ui/cards/%d", c.Key)}, c.Plan == ""
	for _, cards := range a.plans {
		for _, x := range cards {
			shared = shared || x != c && (x.Plan == c.Plan || x.State == "making")
		}
	}
	if !shared {
		dirs = append(dirs, ".dalcy/plans/"+c.Plan)
	}
	a.plans[s] = slices.DeleteFunc(a.plans[s], func(x *Card) bool { return x == c })
	var err error
	for _, d := range dirs {
		err = cmp.Or(err, a.inRoot(func(r *os.Root) error { return r.RemoveAll(d) }))
	}
	a.mu.Unlock()
	a.setCards(s, func() {})
	if err != nil {
		return http.StatusInternalServerError, err.Error()
	}
	return http.StatusNoContent, ""
}
