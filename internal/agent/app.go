package agent

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// Sandbox starts a program in the agent profile; *sandbox.Launcher is one.
type Sandbox interface {
	AgentCommand(ctx context.Context, cfg sandbox.AgentConfig, folder string, args ...string) (*exec.Cmd, func(),
		error)
}

// Config is what the driver launches.
type Config struct {
	Folder             string              // the opened folder, absolute
	StateDir           string              // where the conversation is saved for a later dalcy-ui; "" saves nothing
	Sandbox            sandbox.AgentConfig // its State is ignored: each Claude process gets a new empty file
	Model              string              // passed as --model when set
	Guide              string              // installed dalcy's project guide
	DetectorClasses    string              // labels and IDs configured for the local object detector
	DetectorConfigured bool                // the local object detector is enabled
	Default            string
	Unavailable        map[string]string // nil keeps the configured single agent
}

// Pages is the media app as the chat needs it: the page token check, the loaded revision, the selection and plans.
type Pages interface {
	server.App
	Current(w http.ResponseWriter, s *server.Session, token int64) bool
	Revision(s *server.Session) string
	Selection(s *server.Session) []byte
	ProposePlan(s *server.Session, revision string, ops []json.RawMessage, replace, beforeCuts bool) ([]byte, error)
}

type projectEditor interface {
	StageAgentEdit(s *server.Session, revision, path string) error
	ApplyAgentEdit(ctx context.Context, s *server.Session, revision, path string) (written, diagnostic string, err error)
}

// opsRemover publishes a staged project only if it is the live project with ops removed. A conversation that went
// through object detection may publish nothing else without the user's review.
type opsRemover interface {
	ApplyAgentRemoval(ctx context.Context, s *server.Session, revision, path string) (written, diagnostic string, err error)
}

// mosaicKeeper publishes the direct edits of the turns after a detection turn, and says what a direct edit did to the
// applied mosaics.
type mosaicKeeper interface {
	ApplyAgentEditAfterDetection(ctx context.Context, s *server.Session, revision, path string) (written, diagnostic string, err error)
	UncoveredNotes(s *server.Session, revision string) []string
}

// copyReader says whether the agent's copy of the project at path differs from the project at revision.
type copyReader interface {
	AgentCopyChanged(ctx context.Context, revision, path string) bool
}

// editPlanner makes a plan card from the agent's edited copy of the project. refusal gives why the conversation does not
// allow the copy's new and changed ops, or "".
type editPlanner interface {
	ProposeEdit(s *server.Session, revision, path string, refusal func(ops []json.RawMessage) string) ([]byte, error)
}

type tightener interface {
	Tighten(ctx context.Context, s *server.Session, revision, clip, language string) ([]byte, error)
}

type objectDetector interface {
	DetectObjects(ctx context.Context, s *server.Session, revision, file, classes string, from, to, every, min float64,
		confidence float64, matte bool, padding float64) ([]byte, error)
}

type previewer interface {
	Preview(s *server.Session, revision string) error
}

// App serves the drawer's chat routes and the agent's tools, and passes every other request to the next app.
type App struct {
	cfg       Config
	box       Sandbox
	next      Pages
	editor    projectEditor
	remover   opsRemover
	projectID string

	mu       sync.Mutex
	convs    map[*server.Session]*conv
	selected string
	work     sync.WaitGroup
}

// New returns the chat app. box and next must not be nil.
func New(cfg Config, box Sandbox, next Pages) *App {
	editor, _ := next.(projectEditor)
	remover, _ := next.(opsRemover)
	name := cfg.Default
	if name == "" {
		name = "Claude"
		if cfg.Sandbox.Codex != "" {
			name = "Codex"
		}
	}
	a := &App{cfg: cfg, box: box, next: next, editor: editor, remover: remover, projectID: server.ProjectID(cfg.Folder), convs: map[*server.Session]*conv{}, selected: name}
	if cfg.Unavailable != nil {
		if stored := a.savedAgent(); stored != "" {
			name = stored
		}
	}
	if cfg.Unavailable[name] != "" && cfg.Unavailable[otherAgent(name)] == "" {
		name = otherAgent(name)
	}
	a.selected = name
	return a
}

func otherAgent(name string) string {
	if name == "Claude" {
		return "Codex"
	}
	return "Claude"
}

func (a *App) profile(name string) sandbox.AgentConfig {
	cfg := a.cfg.Sandbox
	if name == "Claude" {
		cfg.Codex = ""
	}
	return cfg
}

// StartSession makes the session's conversation and stops its Claude when the session ends.
func (a *App) StartSession(s *server.Session) {
	a.mu.Lock()
	c := &conv{app: a, s: s}
	c.selectAgent(a.selected)
	a.convs[s] = c
	a.mu.Unlock()
	a.work.Go(func() {
		<-s.Context().Done()
		c.mu.Lock()
		defer c.mu.Unlock()
		c.ended = true
		c.stop("the session ended")
	})
	a.next.StartSession(s)
}

// Busy reports whether any conversation has a turn in progress.
func (a *App) Busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.convs {
		c.mu.Lock()
		working := c.st.Status == "working"
		c.mu.Unlock()
		if working {
			return true
		}
	}
	return false
}

// Wait drains Claude processes after all sessions are cancelled.
func (a *App) Wait() { a.work.Wait() }

// ServeSession serves the chat routes. The page itself comes from the next app with the other web files. Every write
// carries the page token, and only the session's newest page may write.
func (a *App) ServeSession(w http.ResponseWriter, r *http.Request, s *server.Session) {
	a.mu.Lock()
	c := a.convs[s]
	a.mu.Unlock()
	var body struct {
		Text, ID, Revision string
		Agent, Target      string
		Allow, Confirm     bool
		Token, Seq         int64
		Chips              []string
	}
	// Only the chat's own writes are read here; every other request reaches the next app with its body untouched.
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/chat/") {
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if r.URL.Path != "/api/chat/send" && !a.next.Current(w, s, body.Token) {
			return
		}
	}
	code, msg := http.StatusNoContent, ""
	switch r.Method + " " + r.URL.Path {
	case "GET /api/chat":
		c.mu.Lock()
		b, _ := json.Marshal(c.st) // State always marshals
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Dalcy-CSRF", s.CSRF()) // the page's writes carry it; other origins cannot read it
		_, _ = w.Write(b)
		return
	case "POST /api/chat/send":
		code, msg = c.send(w, body.Token, body.Seq, body.Text, body.Revision, body.Agent, body.Chips)
		if code == 0 { // Current already wrote the refusal
			return
		}
	case "POST /api/chat/agent":
		code, msg = a.switchAgent(body.Target)
	case "POST /api/chat/new":
		code, msg = c.clear(w, body.Agent, body.Confirm)
	case "POST /api/chat/answer":
		code, msg = c.answer(body.ID, body.Allow)
	case "POST /api/chat/restart":
		c.mu.Lock()
		if c.staleAgent(body.Agent) {
			code, msg = http.StatusConflict, "The chat agent changed."
		} else {
			c.stop(c.st.Agent + " was restarted; the next message resumes the conversation")
			c.publish()
		}
		c.mu.Unlock()
	default:
		a.next.ServeSession(w, r, s)
		return
	}
	if code != http.StatusNoContent {
		http.Error(w, msg, code)
		return
	}
	w.WriteHeader(code)
}

// ServeAgent answers the MCP bridge's tool calls. get_selection returns the selection or the live revision; propose_plan makes
// a plan card, which only the user's Apply can apply.
func (a *App) ServeAgent(w http.ResponseWriter, r *http.Request, s *server.Session) {
	a.mu.Lock()
	c := a.convs[s]
	a.mu.Unlock()
	codex := a.cfg.Sandbox.Codex != ""
	var active *run
	if c != nil {
		c.mu.Lock()
		codex, active = c.st.Agent == "Codex", c.run
		_, token := s.AgentEndpointFor(c.st.Agent)
		c.mu.Unlock()
		if a.cfg.Unavailable != nil && (active == nil || !s.AgentTokenMatches(r, token)) {
			http.Error(w, "The agent has stopped.", http.StatusForbidden)
			return
		}
	}
	switch r.URL.Path {
	case "/agent/tool/preview":
		var input struct{ Revision string }
		if json.NewDecoder(r.Body).Decode(&input) != nil || input.Revision == "" {
			http.Error(w, "preview takes a project revision", http.StatusBadRequest)
			return
		}
		p, ok := a.next.(previewer)
		if !ok {
			http.Error(w, "preview is unavailable", http.StatusNotImplemented)
			return
		}
		if err := p.Preview(s, input.Revision); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		_, _ = w.Write([]byte(`{"status":"queued"}`))
	case "/agent/tool/get_selection":
		sel := a.next.Selection(s)
		if sel == nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"selection": nil, "revision": a.next.Revision(s)})
			return
		}
		_, _ = w.Write(sel)
	case "/agent/tool/propose_plan":
		if !c.askReview(active) { // before the request is read, so that a malformed one counts too
			http.Error(w, turnEnding, http.StatusConflict)
			return
		}
		var plan mosaicPlanInput
		if err := json.NewDecoder(r.Body).Decode(&plan); err != nil {
			http.Error(w, "propose_plan takes revision and ops", http.StatusBadRequest)
			return
		}
		if plan.EditedFile {
			if len(plan.Ops) > 0 || len(plan.Omissions) > 0 || plan.Replace {
				http.Error(w, "edited_file plans your copy of the project file as it is, so it takes no ops, omissions or replace",
					http.StatusBadRequest)
				return
			}
			b, err := c.proposeEdit(active, plan.Revision)
			if err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			c.markPlanCreated(active, false, nil)
			_, _ = w.Write(b)
			return
		}
		var warnings []string
		mosaicReview := c != nil && c.mosaicPlanRequired(active, plan.Ops)
		if mosaicReview {
			valid, omissions, reason := c.mosaicPlanValidation(active, plan)
			if !valid {
				if reason == "" {
					reason = "The review plan must apply pixelated mosaic with each matching detector matte and exact frame range, or name that known window as an omission. Blur cannot fulfill a mosaic request."
				}
				http.Error(w, reason, http.StatusUnprocessableEntity)
				return
			}
			warnings = omissions
		}
		if codex && (!mosaicReview || !mosaicOnlyOps(plan.Ops)) {
			input, _ := json.Marshal(plan)
			if c == nil || !c.approveCodexPlan(r.Context(), active, "propose_plan", input) {
				http.Error(w, "The plan was declined or its request expired.", http.StatusForbidden)
				return
			}
		}
		b, err := a.next.ProposePlan(s, plan.Revision, plan.Ops, plan.Replace, mosaicReview)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if c != nil {
			c.markPlanCreated(active, mosaicReview, warnings)
		}
		_, _ = w.Write(b)
	case "/agent/tool/tighten":
		if !c.askReview(active) {
			http.Error(w, turnEnding, http.StatusConflict)
			return
		}
		var input struct { // the page reads these names in a request from Codex
			Revision string `json:"revision"`
			Clip     string `json:"clip"`
			Language string `json:"language"`
		}
		if json.NewDecoder(r.Body).Decode(&input) != nil || input.Revision == "" || input.Clip == "" || input.Language == "" {
			http.Error(w, "tighten takes revision, clip and language", http.StatusBadRequest)
			return
		}
		if codex {
			b, _ := json.Marshal(input)
			if c == nil || !c.approveCodexPlan(r.Context(), active, "tighten", b) {
				http.Error(w, "The plan was declined or its request expired.", http.StatusForbidden)
				return
			}
		}
		t, ok := a.next.(tightener)
		if !ok {
			http.Error(w, "tighten is unavailable", http.StatusNotImplemented)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(s.Context(), cancel)
		defer stop()
		b, err := t.Tighten(ctx, s, input.Revision, input.Clip, input.Language)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		_, _ = w.Write(b)
	case "/agent/tool/detect_objects":
		var input struct {
			Revision   string   `json:"revision"`
			File       string   `json:"file"`
			Classes    string   `json:"classes"`
			From       float64  `json:"from"`
			To         float64  `json:"to"`
			Every      *float64 `json:"every"`
			Min        *float64 `json:"min"`
			Confidence *float64 `json:"confidence"`
			Matte      bool     `json:"matte"`
			Padding    *float64 `json:"matte_padding"`
		}
		if json.NewDecoder(r.Body).Decode(&input) != nil || input.Revision == "" || input.File == "" || input.To == 0 {
			http.Error(w, "detect_objects takes revision, project-relative file, from and to", http.StatusBadRequest)
			return
		}
		every, minDuration, confidence := 2.0, 10.0, 0.4
		if input.Every != nil {
			every = *input.Every
		}
		if input.Min != nil {
			minDuration = *input.Min
		}
		if input.Confidence != nil {
			confidence = *input.Confidence
		}
		padding := 0.5
		if input.Padding != nil {
			padding = *input.Padding
		}
		d, ok := a.next.(objectDetector)
		if !ok {
			http.Error(w, "object detection is unavailable", http.StatusNotImplemented)
			return
		}
		if c != nil {
			c.beginDetectionReview()
			defer c.endDetection()
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(s.Context(), cancel)
		defer stop()
		b, err := d.DetectObjects(ctx, s, input.Revision, input.File, input.Classes, input.From, input.To,
			every, minDuration, confidence, input.Matte, padding)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if c != nil && input.Matte {
			var report struct {
				File      string   `json:"file"`
				Classes   []string `json:"classes"`
				MatteFile string   `json:"matte_file"`
				Range     *struct {
					From float64 `json:"from"`
				} `json:"range"`
				Coverage struct {
					Uncovered []sourceRange `json:"uncovered_ranges"`
				} `json:"matte_coverage"`
				Samples []struct {
					Objects []struct {
						Confidence float64    `json:"confidence"`
						Box        [4]float64 `json:"box"` // left, top, right and bottom, as parts of the picture
					} `json:"objects"`
				} `json:"samples"`
			}
			if json.Unmarshal(b, &report) != nil || report.MatteFile == "" || report.File == "" ||
				filepath.ToSlash(filepath.Clean(report.File)) != filepath.ToSlash(filepath.Clean(input.File)) ||
				filepath.IsAbs(report.MatteFile) || strings.HasPrefix(filepath.Clean(report.MatteFile), "..") {
				http.Error(w, "the detector did not produce a reviewable matte", http.StatusConflict)
				return
			}
			classes := detectionClassNames(input.Classes)
			if len(report.Classes) > 0 {
				classes = report.Classes
			}
			if target := c.requestedMosaicTarget(); target != "" && !slices.Contains(classes, target) {
				http.Error(w, "the configured detector did not analyze the requested "+target+" class; no mosaic plan was created", http.StatusUnprocessableEntity)
				return
			}
			if report.Range != nil { // the detection can start earlier than asked
				input.From = report.Range.From
			}
			windows := []server.MosaicWindow{{Clip: report.File, Reason: "clip timing could not be checked"}}
			if provider, ok := a.next.(mosaicWindowProvider); ok {
				windows = provider.MosaicWindows(s, input.Revision, report.File, input.From, input.To)
			}
			if !supportsMatteSpeed(a.cfg.Guide) {
				for i := range windows {
					if windows[i].Reason == "" && windows[i].MatteSpeed != 0 {
						windows[i].Reason = "the clip's speed was changed, and the installed dalcy is too old to play a matte at that speed; " +
							"update dalcy"
						windows[i].FromFrame, windows[i].ToFrame = 0, 0
					}
				}
			}
			markEmptyFrames(windows, input.From, report.Coverage.Uncovered)
			widest := 0.0
			for _, sample := range report.Samples {
				for _, object := range sample.Objects {
					if object.Confidence >= 0.5 { // a weaker box is often not a face at all
						widest = max(widest, object.Box[2]-object.Box[0])
					}
				}
			}
			block := min(128, max(24, math.Ceil(widest*float64(windows[0].Width)/8)))
			c.markMatteRequested(active, mosaicDetection{MatteFile: report.MatteFile, Source: report.File,
				Classes: classes, From: input.From, To: input.To, Windows: windows, Block: block,
				Revision: input.Revision})
			c.noteLateMosaic(active, windows)
			b, err = addTimelineWindows(b, windows, block)
			if err != nil {
				http.Error(w, "the detector result could not be linked to the project timeline", http.StatusConflict)
				return
			}
		}
		_, _ = w.Write(b)
	default:
		http.NotFound(w, r)
	}
}

// sourceRange is a part of a source file in seconds.
type sourceRange struct {
	From float64 `json:"from"`
	To   float64 `json:"to"`
}

// markEmptyFrames adds the black parts of the matte to the windows, in program frames. The matte starts at source second
// from, on the first frame of each window. A frame that is black in part counts as empty.
func markEmptyFrames(windows []server.MosaicWindow, from float64, uncovered []sourceRange) {
	for i := range windows {
		w := &windows[i]
		if w.Reason != "" {
			continue
		}
		for _, r := range uncovered {
			start := w.MatteFrame(int(math.Floor((r.From-from)*float64(w.FPS) + 1e-6)))
			end := w.MatteFrame(int(math.Ceil((r.To-from)*float64(w.FPS) - 1e-6)))
			if start, end = max(start, w.FromFrame), min(end, w.ToFrame); start < end {
				w.Empty = append(w.Empty, server.MosaicRange{Clip: w.Clip, FromFrame: start, ToFrame: end})
			}
		}
	}
}

type mosaicWindowProvider interface {
	MosaicWindows(s *server.Session, revision, file string, from, to float64) []server.MosaicWindow
}

func detectionClassNames(classes string) []string {
	var names []string
	for _, item := range strings.Split(classes, ",") {
		name, _, ok := strings.Cut(strings.TrimSpace(item), ":")
		if ok && name != "" {
			names = append(names, name)
		}
	}
	return names
}

func addTimelineWindows(data []byte, windows []server.MosaicWindow, block float64) ([]byte, error) {
	var report map[string]any
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, err
	}
	report["timeline_windows"], report["block_size"] = windows, block
	return json.Marshal(report)
}
