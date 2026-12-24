package media

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/dalcyhq/dalcy-ui/internal/sandbox"
	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// projectFile is the project dalcy init writes and every other dalcy command reads.
const projectFile = sandbox.ProjectFile

// Project is the edit as the page shows it. Check is `dalcy check --json` as dalcy printed it: the base timeline,
// before cuts. Media gives each media key of the clips a file name and URL for display.
type Project struct {
	Rev   int               `json:"rev"`
	State string            `json:"state"` // none (no project), ready or error
	Error string            `json:"error,omitempty"`
	Check json.RawMessage   `json:"check,omitempty"`
	Media map[string]Source `json:"media,omitempty"`
	// Ops are the project file's ops as written, sent only when the file read has the checked revision, so each one
	// pairs with the Check step of its index.
	Ops              []map[string]any `json:"ops,omitempty"`
	Applied          []string         `json:"applied,omitempty"`
	AppliedOps       []int            `json:"applied_ops,omitempty"`
	AppliedSummaries []string         `json:"applied_summaries,omitempty"`
	AppliedGroups    []int            `json:"applied_groups,omitempty"`

	revision    string // the revision in Check
	observed    string // checked revision, or file state before a failed check
	fps, frames int    // the program's rate, rounded, and its length after the ops
}

type mosaicTimelineClip struct {
	Track int    `json:"track"`
	Path  string `json:"path"`
	Kind  string `json:"kind"`
	Media string `json:"media"`
	In    int    `json:"in_frame"`
	Out   int    `json:"out_frame"`
	Start int    `json:"start_frame"`
	End   int    `json:"end_frame"`
	Speed string `json:"speed"`
}

// Source is one media key's file. File is empty when the project's media map could not be read; the page then shows
// the key. URL is empty when the file cannot be served, and Note says why.
type Source struct {
	File string `json:"file,omitempty"`
	URL  string `json:"url,omitempty"`
	Note string `json:"note,omitempty"`
}

// Selection is what the page has selected, in the coordinate and revision it was made in.
type Selection struct {
	Revision   string  `json:"revision"`
	Coordinate string  `json:"coordinate"`
	Clip       string  `json:"clip,omitempty"` // the clip's ID, or for a clip without one
	Path       string  `json:"path,omitempty"` // its place in the project, as dalcy check gives it
	Frames     *[2]int `json:"frames,omitempty"`
	Playhead   int     `json:"playhead"`
	Program    *int    `json:"program,omitempty"` // the playhead's program frame; nil when a cut removed it
	// Seq grows with each new selection of a page; a lower or equal one is answered and ignored.
	Seq int64 `json:"seq"`
}

const (
	projectPoll   = 100 * time.Millisecond // how often watchProject looks at the project file
	projectChecks = 3                      // how often content is checked that the shown project still differs from
	errorHold     = time.Second            // how long content must stay the same before its error replaces a good project
)

// projectLook is the project file as it was last seen.
type projectLook struct {
	stamp   string    // from projectStamp, of the file that was read
	state   string    // its content, as projectState gives it
	since   time.Time // when this content was first seen
	checks  int       // the checks that did not make it the shown project
	invalid bool      // it has an error which is not shown yet
}

// watchProject loads the project again when another program changed its file, until the session ends.
func (a *App) watchProject(s *server.Session) {
	tick := time.NewTicker(projectPoll)
	defer tick.Stop()
	for {
		select {
		case <-s.Context().Done():
			return
		case <-tick.C:
		}
		a.loading.Lock()
		a.reloadLocked(s)
		a.loading.Unlock()
	}
}

// reloadLocked checks the project file if its content is not that of the shown project, at most projectChecks times for
// the same content. It is called again and again, so it leaves content for later that a program may still be writing:
// content that is new, or that has an error, which would replace a good project. The caller holds a.loading.
func (a *App) reloadLocked(s *server.Session) {
	same := a.unchangedLocked()
	a.mu.Lock()
	shown := a.projects[s]
	a.mu.Unlock()
	if shown.observed == "" || a.look.state == shown.observed {
		a.look.checks = 0
		return
	}
	if a.look.checks >= projectChecks || same < projectPoll/2 || a.look.invalid && same < errorHold {
		return
	}
	a.look.checks++
	p := a.checkLocked(s)
	a.look.invalid = p.State != "ready" && shown.State == "ready"
	if a.look.invalid && a.unchangedLocked() < errorHold {
		return
	}
	if p.State == "ready" && shown.State == "ready" && bytes.Equal(p.Check, shown.Check) {
		return // publishing the same project again would clear the selection
	}
	a.publishProject(s, p)
}

// unchangedLocked looks at the project file and returns for how long it has been the same. It opens the file only when
// its stamp changed, since a preview records every file that is opened while it runs.
func (a *App) unchangedLocked() time.Duration {
	st, err := os.Stat(filepath.Join(a.folder, projectFile))
	if now := projectStamp(st, err); now != a.look.stamp {
		a.look = projectLook{stamp: now, since: time.Now()}
		var data []byte
		err := a.inRoot(func(root *os.Root) error {
			f, err := root.Open(projectFile)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			// The stamp is the opened file's, since the project's link may point to another file by now.
			if st, err := f.Stat(); err == nil {
				a.look.stamp = projectStamp(st, nil)
			}
			data, err = io.ReadAll(f)
			return err
		})
		a.look.state = projectContent(data, err)
	}
	return time.Since(a.look.since)
}

// projectStamp changes with every write to the project file and when another file takes its place. On systems other than
// Linux and macOS it stays the same if the size and modification time do.
func projectStamp(st os.FileInfo, err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	changed, inode := changeStamp(st)
	return fmt.Sprintf("%d %d %d %d", st.Size(), st.ModTime().UnixNano(), changed, inode)
}

// load runs `dalcy check --json` when the folder holds a project and sends the result as the "project" event.
func (a *App) load(s *server.Session) {
	a.loading.Lock()
	defer a.loading.Unlock()
	a.publishProject(s, a.checkLocked(s))
}

// checkLocked checks the project file. The caller holds a.loading.
func (a *App) checkLocked(s *server.Session) Project {
	a.work.active.Add(1)
	defer a.work.active.Add(-1)
	observed := a.projectState()
	p := Project{State: "none"}
	if _, err := os.Lstat(filepath.Join(a.folder, projectFile)); err == nil {
		p = a.check(s)
	}
	if p.State == "ready" {
		p.observed = p.revision
	} else {
		p.observed = observed
	}
	return p
}

// projectState records file changes even when dalcy cannot check the file.
func (a *App) projectState() string {
	var data []byte
	err := a.inRoot(func(root *os.Root) (err error) { data, err = root.ReadFile(projectFile); return err })
	return projectContent(data, err)
}

// projectContent is the revision of a project file with this content, or the error of reading it.
func projectContent(data []byte, err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	return projectRevision(data)
}

func (a *App) publishProject(s *server.Session, p Project) {
	var staleDirs []string
	a.mu.Lock()
	revision := p.revision
	if p.State != "ready" {
		revision = ""
	}
	if v := a.views[s]["viewer"]; v != nil {
		if v.pinned != nil && v.pinned.Revision != revision {
			staleDirs = append(staleDirs, v.pinned.dir)
			v.pinned = nil
		}
		if v.done != nil && v.done.Kind == "draft" && v.done.Revision != revision && v.done.State == "done" {
			staleDirs = append(staleDirs, v.done.dir)
			v.done = nil
		}
		if dir := v.dirs["draft"]; dir != "" && v.done == nil {
			staleDirs = append(staleDirs, dir)
			delete(v.dirs, "draft")
		}
	}
	for i := range a.jobs[s] {
		job := a.jobs[s][i]
		if job.Kind == "draft" && job.Plan == "" && job.State == "done" && job.Revision != revision {
			staleDirs = append(staleDirs, job.dir)
		}
	}
	v := a.views[s]["viewer"]
	markRetiring(v, staleDirs)
	p.Rev = a.projects[s].Rev + 1
	a.projects[s], a.sels[s] = p, nil // a new load may change the revision, so the old selection is dropped
	a.mu.Unlock()
	a.removeRetired(v, staleDirs)
	_ = s.Publish("project", p)
}

func (a *App) check(s *server.Session) Project {
	res, err := a.run.Run(s.Context(), sandbox.DalcyRead, a.folder, "check", "--json")
	if err != nil {
		return Project{State: "error", Error: err.Error()}
	}
	var out checkedProject
	if !out.decode(res) {
		return Project{State: "error", Error: diagnostic(res)}
	}
	return a.project(s, out, res.Stdout)
}

type checkedProject struct {
	Revision string
	Fps      float64
	Frames   int
	Clips    []struct{ Media string }
}

func (p *checkedProject) decode(res sandbox.Result) bool {
	return res.ExitCode == 0 && json.Unmarshal(res.Stdout, p) == nil && p.Revision != ""
}

func (a *App) project(s *server.Session, out checkedProject, check []byte) Project {
	p := Project{State: "ready", Check: check, Media: map[string]Source{}, revision: out.Revision, observed: out.Revision,
		fps: int(math.Round(out.Fps)), frames: out.Frames}
	files, ops := readProject(a.folder, out.Revision)
	p.Ops = ops
	_ = a.inRoot(func(root *os.Root) error {
		p.Applied, p.AppliedOps, p.AppliedSummaries, p.AppliedGroups = appliedAt(root, out.Revision)
		return nil
	})
	for _, c := range out.Clips {
		if c.Media == "" {
			continue // a color or text clip
		}
		src := Source{File: files[c.Media]}
		if src.File == "" {
			src.Note = "no thumbnails: dalcy-ui could not read this key's file from " + projectFile
		} else if url, err := s.Register(src.File); err != nil {
			src.Note = "no thumbnails: dalcy-ui does not send this file to the browser"
		} else {
			src.URL = url
		}
		p.Media[c.Media] = src
	}
	return p
}

// MosaicWindows maps a detected source-time range to each active clip occurrence in the loaded project. It keeps
// retimed clips unsupported until their matte playback can be proven frame-aligned.
func (a *App) MosaicWindows(s *server.Session, revision, file string, from, to float64) []server.MosaicWindow {
	a.mu.Lock()
	p := a.projects[s]
	a.mu.Unlock()
	if p.State != "ready" || p.revision != revision {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: "the project revision changed before the detector range could be aligned"}}
	}
	var checked struct {
		FPS    int                  `json:"fps"`
		Width  int                  `json:"width"`
		Height int                  `json:"height"`
		Clips  []mosaicTimelineClip `json:"clips"`
	}
	if json.Unmarshal(p.Check, &checked) != nil || checked.FPS <= 0 || checked.Width <= 0 || checked.Height <= 0 {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: "the current project does not expose frame-accurate clip timing"}}
	}
	trackKinds, err := a.timelineTrackKinds()
	if err != nil {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: "the current video tracks could not be checked"}}
	}
	file = filepath.ToSlash(filepath.Clean(file))
	if hasTimelineCut(p.Ops) {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: "earlier cuts move clip frames; this matte cannot be aligned safely"}}
	}
	var windows []server.MosaicWindow
	var videoClips []mosaicTimelineClip
	for _, clip := range checked.Clips {
		if clip.Track >= 0 && clip.Track < len(trackKinds) && trackKinds[clip.Track] == "video" {
			videoClips = append(videoClips, clip)
		}
	}
	for _, clip := range checked.Clips {
		if clip.Track < 0 || clip.Track >= len(trackKinds) || trackKinds[clip.Track] != "video" ||
			clip.Media == "" || clip.Kind != "media" ||
			filepath.ToSlash(filepath.Clean(p.Media[clip.Media].File)) != file {
			continue
		}
		window := server.MosaicWindow{Clip: clip.Path, Source: file, FPS: checked.FPS}
		sourceFile := p.Media[clip.Media].File
		sourceAspect, probeErr := a.videoDisplayAspect(s.Context(), sourceFile)
		if probeErr != "" {
			window.Reason = "the source dimensions could not be checked against the timeline"
			windows = append(windows, window)
			continue
		}
		timelineAspect := float64(checked.Width) / float64(checked.Height)
		if math.Abs(sourceAspect/timelineAspect-1) > 1e-9 {
			window.Reason = "the source and timeline have different aspect ratios, so the matte would not follow Dalcy's fitted picture"
			windows = append(windows, window)
			continue
		}
		if reason := a.clipSpatialReason(clip.Path); reason != "" {
			window.Reason = reason
			windows = append(windows, window)
			continue
		}
		if clip.Speed != "" && clip.Speed != "1/1" {
			window.Reason = "the clip is retimed, so the detector matte cannot be aligned safely"
			windows = append(windows, window)
			continue
		}
		clipFrom, clipTo := float64(clip.In)/float64(checked.FPS), float64(clip.Out)/float64(checked.FPS)
		requestedFromFrame := math.Round(from * float64(checked.FPS))
		if math.Abs(from*float64(checked.FPS)-requestedFromFrame) > 1e-6 || float64(clip.In) > requestedFromFrame {
			window.Reason = "the clip starts after the matte's first frame, so the mask would be shifted in time"
			windows = append(windows, window)
			continue
		}
		mappedFrom, mappedTo := math.Max(from, clipFrom), math.Min(to, clipTo)
		if to <= from || mappedTo <= mappedFrom {
			window.Reason = "the detected range does not cover this clip occurrence"
			windows = append(windows, window)
			continue
		}
		window.FromFrame = clip.Start + int(math.Round((mappedFrom-clipFrom)*float64(checked.FPS)))
		window.ToFrame = clip.Start + int(math.Ceil((mappedTo-clipFrom)*float64(checked.FPS)-1e-9))
		if window.FromFrame < clip.Start || window.ToFrame > clip.End || window.ToFrame <= window.FromFrame {
			window.FromFrame, window.ToFrame = 0, 0
			window.Reason = "the detected range falls outside the active clip frames"
		}
		if window.Reason == "" && overlapsOtherVideo(videoClips, clip.Path, window.FromFrame, window.ToFrame) {
			window.FromFrame, window.ToFrame = 0, 0
			window.Reason = "another video clip overlaps this time range, so source coordinates are ambiguous"
		}
		windows = append(windows, window)
	}
	if len(windows) == 0 {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: "the detected source is not used by an active video clip in this project"}}
	}
	return windows
}

func (a *App) timelineTrackKinds() ([]string, error) {
	root, err := os.OpenRoot(a.folder)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(projectFile)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Tracks []struct {
			Kind string `yaml:"kind"`
		} `yaml:"tracks"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	kinds := make([]string, len(doc.Tracks))
	for i, track := range doc.Tracks {
		kinds[i] = track.Kind
	}
	return kinds, nil
}

func (a *App) videoDisplayAspect(ctx context.Context, file string) (float64, string) {
	if file == "" {
		return 0, "source file is missing"
	}
	probe, err := a.probe(ctx, file)
	if err != "" {
		return 0, err
	}
	var out struct {
		Video *struct {
			Width    int    `json:"width"`
			Height   int    `json:"height"`
			Rotation int    `json:"rotation"`
			SAR      string `json:"sample_aspect_ratio"`
		} `json:"video"`
	}
	if json.Unmarshal(probe, &out) != nil || out.Video == nil || out.Video.Width <= 0 || out.Video.Height <= 0 {
		return 0, "source dimensions are missing"
	}
	rotation := out.Video.Rotation % 360
	if rotation < 0 {
		rotation += 360
	}
	if rotation != 0 && rotation != 90 && rotation != 180 && rotation != 270 {
		return 0, "source rotation is not a right angle"
	}
	sarWidth, sarHeight := 1, 1
	if sar := strings.TrimSpace(out.Video.SAR); sar != "" && sar != "N/A" {
		parts := strings.Split(sar, ":")
		if len(parts) != 2 {
			return 0, "source pixel aspect ratio is invalid"
		}
		var parseErr error
		sarWidth, parseErr = strconv.Atoi(parts[0])
		if parseErr != nil || sarWidth <= 0 {
			return 0, "source pixel aspect ratio is invalid"
		}
		sarHeight, parseErr = strconv.Atoi(parts[1])
		if parseErr != nil || sarHeight <= 0 {
			return 0, "source pixel aspect ratio is invalid"
		}
	}
	aspect := float64(out.Video.Width) / float64(out.Video.Height)
	pixelAspect := float64(sarWidth) / float64(sarHeight)
	// probe --json has already swapped width and height for quarter-turns. The stored pixel aspect ratio still runs
	// along the unrotated axes, so its contribution is inverted for the displayed picture.
	if rotation == 90 || rotation == 270 {
		aspect /= pixelAspect
	} else {
		aspect *= pixelAspect
	}
	return aspect, ""
}

func hasTimelineCut(ops []map[string]any) bool {
	for _, op := range ops {
		if op["op"] == "range.cut" {
			return true
		}
		if op["op"] == "layer.add" {
			if _, ok := op["rect"]; ok {
				return true
			}
			if hasSpatialKey(op["effects"]) {
				return true
			}
		}
	}
	return false
}

func hasSpatialKey(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		for key, nested := range value {
			if key == "transform" || key == "crop" || hasSpatialKey(nested) {
				return true
			}
		}
	case []any:
		for _, item := range value {
			if hasSpatialKey(item) {
				return true
			}
		}
	}
	return false
}

func overlapsOtherVideo(clips []mosaicTimelineClip, target string, from, to int) bool {
	for _, clip := range clips {
		if clip.Path != target && clip.Kind == "media" && clip.Start < to && from < clip.End {
			return true
		}
	}
	return false
}

func (a *App) clipSpatialReason(path string) string {
	root, err := os.OpenRoot(a.folder)
	if err != nil {
		return "the clip's spatial effects could not be checked"
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(projectFile)
	if err != nil {
		return "the clip's spatial effects could not be checked"
	}
	var doc struct {
		Tracks []struct {
			Clips []struct {
				Effects []map[string]any `yaml:"effects"`
			} `yaml:"clips"`
		} `yaml:"tracks"`
	}
	if yaml.Unmarshal(data, &doc) != nil {
		return "the clip's spatial effects could not be checked"
	}
	trackText, rest, ok := strings.Cut(strings.TrimPrefix(path, "tracks["), "].clips[")
	indexText, suffixOK := strings.CutSuffix(rest, "]")
	track, trackErr := strconv.Atoi(trackText)
	index, indexErr := strconv.Atoi(indexText)
	if !strings.HasPrefix(path, "tracks[") || !ok || !suffixOK || trackErr != nil || indexErr != nil || track < 0 ||
		track >= len(doc.Tracks) ||
		index < 0 || index >= len(doc.Tracks[track].Clips) {
		return "the clip's spatial effects could not be checked"
	}
	for _, effect := range doc.Tracks[track].Clips[index].Effects {
		for name := range effect {
			switch strings.ToLower(name) {
			case "transform", "crop":
				return "the clip is cropped or transformed, so source-space detector boxes cannot be aligned safely"
			}
		}
	}
	return ""
}

// readProject reads the project file for display: the media map (a file name per key), and the ops when the file's
// bytes are the checked revision (dalcy names a revision by the SHA-256 of the file). dalcy-ui reads nothing else of
// the project file. Any failure returns nothing, and the page shows the keys and the checked steps alone.
func readProject(folder, revision string) (map[string]string, []map[string]any) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(projectFile)
	var doc struct {
		Media map[string]string
		Ops   []map[string]any
	}
	if err != nil || yaml.Unmarshal(b, &doc) != nil {
		return nil, nil
	}
	if projectRevision(b) != revision {
		return doc.Media, nil
	}
	return doc.Media, doc.Ops
}

// newEdit runs `dalcy init` for a folder without a project. The server refuses when the project exists, and dalcy
// refuses again (without --force) when one appears in between, so an existing project is never replaced. Only the
// session's newest page may ask.
func (a *App) newEdit(w http.ResponseWriter, r *http.Request, s *server.Session) {
	var req struct{ Token int64 }
	_ = json.NewDecoder(r.Body).Decode(&req) // a body without a token is refused below
	a.mu.Lock()
	ok := a.current(w, s, req.Token)
	a.mu.Unlock()
	if !ok {
		return
	}
	if _, err := os.Lstat(filepath.Join(a.folder, projectFile)); err == nil {
		http.Error(w, projectFile+" already exists; dalcy-ui never replaces a project", http.StatusConflict)
		return
	}
	res, err := a.run.Run(s.Context(), sandbox.DalcyInit, a.folder, "init", "--json", ".")
	switch {
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	case res.ExitCode != 0:
		http.Error(w, diagnostic(res), http.StatusConflict)
	default:
		a.load(s)
		w.WriteHeader(http.StatusNoContent)
	}
}

// selectionPost keeps the page's selection for get_selection. It must name the loaded revision and the base
// coordinate, the only one the timeline has before dalcy reports the program after cuts.
func (a *App) selectionPost(w http.ResponseWriter, r *http.Request, s *server.Session) {
	var req struct {
		Selection
		Token int64 // the page token; the agent never sees it
	}
	err := json.NewDecoder(r.Body).Decode(&req)
	sel := req.Selection
	if err != nil || sel.Coordinate != "base" {
		http.Error(w, "a selection takes revision, coordinate base, clip or path, frames, playhead, seq",
			http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.current(w, s, req.Token) {
		return
	}
	p := a.projects[s]
	if p.State != "ready" || p.revision != sel.Revision {
		http.Error(w, "the selection names a revision that is not loaded", http.StatusConflict)
		return
	}
	if _, newer := a.take(s, "selection", req.Token, sel.Seq); newer {
		a.sels[s] = &sel
	}
	w.WriteHeader(http.StatusNoContent)
}

// Selection returns the session's selection as JSON for the agent's get_selection, or nil when nothing is selected.
func (a *App) Selection(s *server.Session) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sels[s] == nil {
		return nil
	}
	b, _ := json.Marshal(a.sels[s]) // a Selection always marshals
	return b
}
