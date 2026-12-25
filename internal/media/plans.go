package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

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
	Changes   []string        `json:"changes,omitempty"` // what an edited project file changes; its plan has no steps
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
	// Warnings name the frames that the plan leaves without the mosaic they have.
	Warnings     []string `json:"warnings,omitempty"`
	ApplyRequest string   `json:"apply_request,omitempty"` // the browser request that produced this Apply state

	records []record  // what each preview of the card read; Apply needs every one to still hold
	atOp    bool      // use the first proposed step when the user supplied no program frame
	fps     int       // the saved candidate's program frame rate
	next    int64     // the generation of the newest preview asked for: only it may replace the one shown
	dirs    [3]string // the folders of the jobs that made Before, After and Draft, which the card owns
}

// cardList is the session's cards; rev grows with every change, as for jobs.
type cardList struct {
	Rev     int64         `json:"rev"`
	Cards   []Card        `json:"cards"`
	Refusal *applyRefusal `json:"apply_refusal,omitempty"`
}

type applyRefusal struct {
	Request    string `json:"request"`
	Note       string `json:"note"`
	Superseded bool   `json:"superseded,omitempty"`
}

// planID is the form of dalcy's plan IDs.
var planID = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// setCards changes the session's cards under the lock and sends them.
func (a *App) setCards(s *server.Session, change func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change()
	a.publishCardsLocked(s)
}

// publishCardsLocked keeps the session's latest event in revision order.
func (a *App) publishCardsLocked(s *server.Session) {
	a.planRev[s]++
	_ = s.Publish("plans", a.cardsLocked(s))
}

// cardsLocked returns the session's cards. a.mu is held.
func (a *App) cardsLocked(s *server.Session) cardList {
	out := []Card{}
	for _, c := range a.plans[s] {
		out = append(out, *c)
	}
	list := cardList{Rev: a.planRev[s], Cards: out}
	if refusal, ok := a.applyRefusals[s]; ok {
		list.Refusal = &refusal
	}
	return list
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

// newCard checks a plan's shape and revision before dalcy runs and adds its card.
func (a *App) newCard(s *server.Session, origin, name, revision string, ops []json.RawMessage, frame int, requireOps bool) (*Card,
	int, string) {
	if requireOps && len(ops) == 0 || len(ops) > 50 || name == "" || len(name) > 200 {
		return nil, http.StatusBadRequest, "a plan takes a name and 1 to 50 ops"
	}
	for _, op := range ops {
		var m map[string]json.RawMessage
		if json.Unmarshal(op, &m) != nil || m == nil {
			return nil, http.StatusBadRequest, "each op must be an object"
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if p := a.projects[s]; p.State != "ready" || p.revision != revision {
		return nil, http.StatusConflict, projectChanged
	}
	a.planN++
	c := &Card{Key: a.planN, Origin: origin, Name: name, Base: revision, Frame: max(frame, 0), State: "making",
		atOp: frame < 0}
	a.plans[s] = append(a.plans[s], c)
	a.planRev[s]++
	return c, 0, ""
}

const projectChanged = "the project changed; get_selection gives the new revision"

// makePlan writes the card's ops to .dalcy/ui/ops/<key>.json, runs `dalcy edit plan` on them, and then previews the
// plan. With replace, a layer.add with the ID of a layer in the project takes its place. With
// beforeCuts the new layers go before the project's first cut. It returns dalcy's plan JSON, or why there is no plan.
func (a *App) makePlan(s *server.Session, c *Card, ops []json.RawMessage, replace, beforeCuts bool) ([]byte, error) {
	if c.Origin == "user" { // the user may accept what an agent's plan is refused for
		for _, layer := range layerAdds(ops) {
			if matte := detectorMatte(layer); matte != "" {
				a.setCards(s, func() {
					c.Warnings = append(c.Warnings, fmt.Sprintf("dalcy-ui did not check which frames the detector's matte %s covers. "+
						"Look at the whole layer before you apply this plan.", matte))
				})
			}
		}
	}
	var flags []string
	if replace {
		flags = append(flags, "--replace")
	}
	if beforeCuts {
		flags = append(flags, "--before-cuts")
	}
	var settled []string
	if beforeCuts { // the plan answers a detection, and the agent package has compared these layers with the old ones
		for _, layer := range layerAdds(ops) {
			if id, named := layer["id"].(string); named {
				settled = append(settled, id)
			}
		}
	}
	b, _ := json.Marshal(ops) // checked ops always marshal
	return a.runPlan(s, c, fmt.Sprintf(".dalcy/ui/ops/%d.json", c.Key), b, settled, append(flags, "--ops")...)
}

// runPlan writes b to file, runs `dalcy edit plan` with it as the value of the last flag, and finishes the plan.
func (a *App) runPlan(s *server.Session, c *Card, file string, b []byte, settled []string, flags ...string) ([]byte, error) {
	fail := func(note string) ([]byte, error) {
		a.setCards(s, func() { c.State, c.Note = "failed", note })
		return nil, errors.New(note)
	}
	if err := a.write(file, b); err != nil {
		return fail(err.Error())
	}
	args := append([]string{"edit", "plan", "--base", c.Base, "--json"}, flags...)
	res, err := a.run.Run(s.Context(), sandbox.DalcyRead, a.folder, append(args, file)...)
	if err != nil {
		return fail(err.Error())
	}
	if res.ExitCode != 0 && strings.Contains(string(res.Stderr), "not defined: -candidate") {
		return fail("the installed dalcy is too old to preview an edited project file: its edit plan command lacks --candidate. Install a newer dalcy")
	}
	return a.finishPlan(s, c, res, settled)
}

// finishPlan puts the plan that dalcy made on the card and starts its preview. The card warns of the frames that lose a
// mosaic, except one of the layers in settled.
func (a *App) finishPlan(s *server.Session, c *Card, res sandbox.Result, settled []string) ([]byte, error) {
	fail := func(state, note string) ([]byte, error) {
		a.setCards(s, func() { c.State, c.Note = state, note })
		return nil, errors.New(note)
	}
	var out struct {
		Plan      string
		Base      string `json:"base_revision"`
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
	case !planID.MatchString(out.Plan) || out.Candidate == "" || out.Base != c.Base:
		return fail("failed", "dalcy edit plan printed an unexpected result")
	}
	texts, err := a.texts(projectFile, ".dalcy/plans/"+out.Plan+"/"+projectFile)
	if err != nil {
		return fail("failed", err.Error())
	}
	var candidate struct {
		Output struct{ FPS int }
	}
	if err := yaml.Unmarshal([]byte(texts[1]), &candidate); err != nil || candidate.Output.FPS < 1 {
		return fail("failed", "the saved plan has no valid output frame rate")
	}
	warnings := a.planWarnings(s, c.Base, out.Plan, texts, settled)
	a.setCards(s, func() {
		c.Plan, c.Candidate, c.Frames, c.Steps, c.Project, c.State = out.Plan, out.Candidate, out.Frames, out.Steps,
			texts, "previewing"
		c.Warnings = append(c.Warnings, warnings...)
		c.fps = candidate.Output.FPS
		if len(c.Changes) > 0 { // both stills need the frame, and the edit can make the program longer or shorter
			var live struct{ Frames int }
			if p := a.projects[s]; p.revision == c.Base && json.Unmarshal(p.Check, &live) == nil && live.Frames > 0 {
				c.Frame = min(c.Frame, live.Frames-1)
			}
			c.Frame = max(0, min(c.Frame, c.Frames-1))
		}
		if c.atOp {
			var steps []struct {
				Index int `json:"index"`
				From  int `json:"from_frame"`
			}
			var live struct {
				Steps []checkedStep `json:"steps"`
			}
			if json.Unmarshal(c.Steps, &steps) == nil && len(steps) > 0 {
				// The step counts the frames at its place in the list; the project's later cuts move them.
				var later [][2]int
				if p := a.projects[s]; p.revision == c.Base && json.Unmarshal(p.Check, &live) == nil {
					for i, step := range live.Steps {
						if step.Op == "range.cut" && i >= steps[0].Index {
							later = append(later, [2]int{step.From, step.To})
						}
					}
				}
				c.Frame = max(0, min(server.AfterCuts(steps[0].From, later), c.Frames-1))
			}
		}
	})
	a.work.Go(func() { a.preview(s, c, "still") })
	if len(warnings) == 0 {
		return res.Stdout, nil
	}
	var reply map[string]json.RawMessage
	if err := json.Unmarshal(res.Stdout, &reply); err != nil {
		return nil, err
	}
	reply["mosaic_warnings"], _ = json.Marshal(warnings) // strings always marshal
	return json.Marshal(reply)
}

// planWarnings compares the mosaics of the plan with those of the project at base; texts are the two project files.
func (a *App) planWarnings(s *server.Session, base, plan string, texts, settled []string) []string {
	if doc, err := decodeProject([]byte(texts[0])); err == nil && !hasKey(doc, "mosaic") {
		return nil
	}
	a.mu.Lock()
	var live []byte
	if p := a.projects[s]; p.revision == base {
		live = p.Check
	}
	a.mu.Unlock()
	// Without a check of the plan the warning says that the mosaics could not be compared.
	res, err := a.run.Run(s.Context(), sandbox.DalcyRead, a.folder, "check", "--plan", plan, "--json")
	if err != nil || res.ExitCode != 0 {
		res.Stdout = nil
	}
	notes := uncoveredNotes([]byte(texts[0]), live, []byte(texts[1]), res.Stdout, settled...)
	for i := range notes {
		notes[i] = strings.NewReplacer("Undo the edit", "Discard this plan", "This edit", "This plan", "After this edit",
			"After this plan").Replace(notes[i])
	}
	return notes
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
	err := a.inRoot(func(r *os.Root) (err error) {
		if x, _, err = readRegular(context.Background(), r, from, 0); err == nil {
			y, _, err = readRegular(context.Background(), r, to, 0)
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
	plan, f, frames, fps, gen := c.Plan, c.Frame, c.Frames, c.fps, c.next
	liveFPS := a.projects[s].fps
	a.mu.Unlock()
	f = min(f, frames-1)
	before := &Job{Kind: "still", From: f, To: f + 1, FPS: liveFPS}
	j := &Job{Kind: kind, Plan: plan, From: f, To: f + 1, FPS: fps}
	args := []string{"still", "--plan", plan, "--at", fmt.Sprintf("%df", f), "--json"}
	ok := true
	if kind == "draft" { // from one second before the frame to four after it, as the viewer's drafts
		j.From, j.To = max(f-fps, 0), min(f+4*fps, frames)
		args = []string{"render", "--plan", plan, "--range", fmt.Sprintf("%df-%df", j.From, j.To), "--draft", "--json"}
	} else {
		_, _, ok = a.runJob(s.Context(), s, before, ".dalcy/preview", "still", "--at", fmt.Sprintf("%df", c.Frame), "--json")
	}
	var rec record
	if ok {
		_, rec, ok = a.runJob(s.Context(), s, j, ".dalcy/plans/"+plan+"/preview", args...)
	}
	var drop []string
	a.setCards(s, func() { drop = c.settle(gen, kind, before, j, rec, ok) })
	_ = a.remove(drop...)
}

// settle is the one place a finished preview changes what the card shows, under the lock. It returns the job folders
// that go with that change: the ones whose files the card showed and no longer does, or the preview's own when the
// card does not show them (a failed or outdated preview). A failed draft leaves the stills and the record set as they
// were.
func (c *Card) settle(gen int64, kind string, before, j *Job, rec record, ok bool) []string {
	own := []string{before.dir, j.dir} // before did not run for a draft
	switch {
	case gen != c.next: // a newer preview was asked for: only it may replace the one shown
	case ok && kind == "draft":
		c.records, c.Draft, c.State, c.Note = append(c.records, rec), j.Files["video"], "ready", ""
		own, c.dirs[2] = []string{c.dirs[2]}, j.dir
	case ok: // the new record set replaces the old one whole; the old draft goes with its generation
		c.records, c.Before, c.After, c.Draft, c.State, c.Note = []record{rec}, before.Files["image"],
			j.Files["image"], "", "ready", ""
		own, c.dirs, c.Gen = slices.Clone(c.dirs[:]), [3]string{before.dir, j.dir}, gen // not c.dirs[:], which the new array fills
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
func (a *App) startApplyLocked(s *server.Session, c *Card, candidate, requestID string) (int, string) {
	switch {
	case c == nil:
		return http.StatusNotFound, "this session made no such plan"
	case c.Candidate == "" || c.Candidate != candidate:
		return http.StatusConflict, "the card shows another candidate"
	case c.State != "ready" && c.State != "changed":
		return http.StatusConflict, "this plan is " + c.State
	case slices.ContainsFunc(a.plans[s], func(card *Card) bool { return card.State == "applying" }):
		return http.StatusConflict, "another plan is applying"
	}
	c.State, c.Note, c.ApplyRequest = "applying", "", requestID
	a.publishCardsLocked(s)
	return http.StatusNoContent, ""
}

func (a *App) apply(s *server.Session, c *Card) (int, string) {
	recs := c.records
	end := func(code int, state, note string) (int, string) {
		a.setCards(s, func() { c.State, c.Note = state, note })
		return code, note
	}
	leave, _ := a.enter(context.Background(), nil) // no preview writes while the digest is checked and dalcy applies
	defer leave()
	ok := len(recs) > 0
	for _, rec := range recs {
		ok = ok && rec.still(a.folder, &a.hashes)
	}
	if !ok {
		return end(http.StatusConflict, "changed", "files changed since this preview")
	}
	var res sandbox.Result
	a.writes.Lock()
	err := a.inRoot(func(root *os.Root) error {
		live, _, err := projectBytes(root)
		if err != nil {
			return err
		}
		if projectRevision(live) == c.Base { // at any other revision dalcy changes nothing
			back, err := recordChange(root, live, c.Candidate)
			if err != nil {
				return err
			}
			defer back()
			if err := saveAppliedPlan(root, c, live); err != nil {
				return err
			}
		}
		res, err = a.run.Run(s.Context(), sandbox.DalcyWrite, a.folder, "edit", "apply", "--plan", c.Plan, "--json")
		if err == nil && res.ExitCode == 0 {
			_ = commitApplied(root, c.Candidate) // it matches only a record of this plan
		}
		return err
	})
	a.writes.Unlock()
	if err != nil {
		return end(http.StatusInternalServerError, "failed", err.Error())
	}
	var out struct{ Status string }
	_ = json.Unmarshal(res.Stdout, &out)
	switch {
	case res.ExitCode == 0 && (out.Status == "applied" || out.Status == "already_applied"):
		a.kickProject(s)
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

// ProposePlan runs the agent's propose_plan and returns dalcy's plan JSON or the reason there is none.
func (a *App) ProposePlan(s *server.Session, revision string, ops []json.RawMessage, replace, beforeCuts bool) ([]byte, error) {
	a.mu.Lock()
	frame := -1
	if sel := a.sels[s]; sel != nil && sel.Program != nil {
		frame = *sel.Program
	}
	p := a.projects[s]
	a.mu.Unlock()
	if p.State != "ready" || p.revision != revision {
		return nil, errors.New(projectChanged)
	}
	if msg := mosaicRefusal(p.Ops, ops, replace, beforeCuts); msg != "" {
		return nil, errors.New(msg)
	}
	c, _, msg := a.newCard(s, "agent", "Suggested edit", revision, ops, frame, true)
	if c == nil {
		return nil, errors.New(msg)
	}
	a.setCards(s, func() {})
	return a.makePlan(s, c, ops, replace, beforeCuts)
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
		ApplyRequest    string `json:"apply_request"`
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
	if len(req.ApplyRequest) > 64 || kind == "apply-status" && req.ApplyRequest == "" {
		a.mu.Unlock()
		http.Error(w, "invalid apply request ID", http.StatusBadRequest)
		return
	}
	c := a.card(s, req.Key)
	if kind == "apply-status" {
		list := a.applyStatusLocked(s, c, req.Token, req.Seq, req.ApplyRequest)
		a.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)
		return
	}
	_, newer := a.take(s, kind, req.Token, req.Seq)
	code, msg := http.StatusNoContent, ""
	if kind == "apply" && newer {
		code, msg = a.startApplyLocked(s, c, req.Candidate, req.ApplyRequest)
		if msg != "" && req.ApplyRequest != "" {
			a.refuseApplyLocked(s, req.ApplyRequest, msg)
		}
	}
	a.mu.Unlock()
	switch {
	case !newer: // a resend: its outcome is already on the card
	case kind == "apply":
		if code == http.StatusNoContent {
			code, msg = a.apply(s, c)
		}
	case kind == "plan":
		var c *Card
		if c, code, msg = a.newCard(s, "user", req.Name, req.Revision, req.Ops, req.Frame, true); c != nil {
			code = http.StatusNoContent
			a.setCards(s, func() {})
			a.work.Go(func() { _, _ = a.makePlan(s, c, req.Ops, false, false) })
		}
	case c == nil:
		code, msg = http.StatusNotFound, "this session made no such plan"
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

func (a *App) refuseApplyLocked(s *server.Session, request, note string) {
	a.applyRefusals[s] = applyRefusal{Request: request, Note: note}
	a.publishCardsLocked(s)
}

// applyStatusLocked reads a known outcome or consumes the sequence of a request that has yet to arrive.
func (a *App) applyStatusLocked(s *server.Session, c *Card, token, seq int64, request string) cardList {
	if (c == nil || c.ApplyRequest != request) && a.applyRefusals[s].Request != request {
		if _, newer := a.take(s, "apply", token, seq); !newer {
			list := a.cardsLocked(s)
			list.Refusal = &applyRefusal{Request: request, Superseded: true,
				Note: "This Apply request can no longer run. Its earlier outcome is unavailable."}
			return list
		}
		a.refuseApplyLocked(s, request, "Apply did not reach the server and can be tried again.")
	}
	return a.cardsLocked(s)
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
	c.State, c.ApplyRequest = "previewing", ""
	a.planRev[s]++
	a.work.Go(func() {
		a.setCards(s, func() {})
		a.preview(s, c, what)
	})
	return http.StatusNoContent, ""
}

// discard drops a card that no job is working for, with its job folders, and its plan's directory unless
// another card of any session has the same plan or is still making one. The lock is held while the folders go, so
// no new card starts its plan in between.
func (a *App) discard(s *server.Session, c *Card) (int, string) {
	a.mu.Lock()
	if c.State == "making" || c.State == "previewing" || c.State == "applying" {
		a.mu.Unlock()
		return http.StatusConflict, "this plan is " + c.State
	}
	dirs, shared := c.dirs[:], c.Plan == ""
	for _, cards := range a.plans {
		for _, x := range cards {
			shared = shared || x != c && (x.Plan == c.Plan || x.State == "making")
		}
	}
	if !shared {
		dirs = append(dirs, ".dalcy/plans/"+c.Plan)
	}
	a.plans[s] = slices.DeleteFunc(a.plans[s], func(x *Card) bool { return x == c })
	err := a.remove(dirs...)
	a.mu.Unlock()
	a.setCards(s, func() {})
	if err != nil {
		return http.StatusInternalServerError, err.Error()
	}
	return http.StatusNoContent, ""
}
