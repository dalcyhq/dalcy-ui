package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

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
	// Ops are the project file's ops as written, of the bytes that were checked, so each one pairs with the Check step
	// of its index.
	Ops              []map[string]any `json:"ops,omitempty"`
	Applied          []string         `json:"applied,omitempty"`
	AppliedOps       []int            `json:"applied_ops,omitempty"`
	AppliedSummaries []string         `json:"applied_summaries,omitempty"`
	AppliedGroups    []int            `json:"applied_groups,omitempty"`
	AppliedError     string           `json:"applied_error,omitempty"` // why the applied-edits history is unreadable
	// Off are the turned-off edits, and Tracks the names of the tracks that can be turned off.
	Off    []OffEdit `json:"off,omitempty"`
	Tracks []string  `json:"tracks,omitempty"`

	revision    string // the revision in Check
	fps, frames int    // the program's rate, rounded, and its length after the ops
}

type mosaicTimelineClip struct {
	ID    string `json:"id"`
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

// rate is the clip's constant speed, or false for a speed that varies.
func (clip mosaicTimelineClip) rate() (server.Speed, bool) {
	if clip.Speed == "" {
		return server.Speed{P: 1, Q: 1}, true
	}
	var s server.Speed
	n, err := fmt.Sscanf(clip.Speed, "%d/%d", &s.P, &s.Q)
	return s, err == nil && n == 2 && s.P > 0 && s.Q > 0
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

// publishProject makes p the session's project and sends it as the "project" event. Only the session's owner calls it.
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
	if p.State != "ready" || p.revision != a.projects[s].revision {
		a.sels[s] = nil // a selection names the revision it was made in
	}
	a.projects[s] = p
	a.mu.Unlock()
	_ = s.Publish("project", p)
	if len(staleDirs) > 0 {
		a.cleanup.Go(func() { a.removeRetired(v, staleDirs) }) // nothing shows a retiring draft
	}
}

// project builds the page's project from a good check of data, the project file's bytes, so the media names, the ops
// and the revision belong together.
func (a *App) project(s *server.Session, answer checkAnswer, data []byte, hist, off snapshot) Project {
	out := answer.out
	p := Project{State: "ready", Check: answer.stdout, Media: map[string]Source{}, revision: out.Revision,
		fps: int(math.Round(out.Fps)), frames: out.Frames}
	var doc struct {
		Media map[string]string
		Ops   []map[string]any
	}
	if yaml.Unmarshal(data, &doc) != nil {
		doc.Media, doc.Ops = nil, nil // the page shows the keys and the checked steps alone
	}
	p.Ops = doc.Ops
	p.setApplied(hist)
	a.setOff(&p, data, off)
	for _, c := range out.Clips {
		if c.Media == "" {
			continue // a color or text clip
		}
		src := Source{File: doc.Media[c.Media]}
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

// setApplied sets the applied edits that the history gives for the project's revision.
func (p *Project) setApplied(hist snapshot) {
	p.Applied, p.AppliedOps, p.AppliedSummaries, p.AppliedGroups = appliedAt(hist.data, p.revision)
	p.AppliedError = ""
	if hist.state == fileUnreadable {
		p.AppliedError = hist.msg
	}
}

func (p *Project) sameApplied(q Project) bool {
	return p.AppliedError == q.AppliedError && slices.Equal(p.Applied, q.Applied) &&
		slices.Equal(p.AppliedOps, q.AppliedOps) && slices.Equal(p.AppliedSummaries, q.AppliedSummaries) &&
		slices.Equal(p.AppliedGroups, q.AppliedGroups)
}

// MosaicWindows maps a detected source-time range to each active clip occurrence in the loaded project. A clip with a
// constant speed needs a matte with that speed; one whose speed varies is unsupported.
func (a *App) MosaicWindows(s *server.Session, revision, file string, from, to float64) []server.MosaicWindow {
	a.mu.Lock()
	p := a.projects[s]
	a.mu.Unlock()
	if p.State != "ready" || p.revision != revision {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: "the project revision changed before the detector range could be aligned"}}
	}
	// The transitions and effects come from one read of the file, at the revision that gave the clip times.
	var live []byte
	err := a.inRoot(func(root *os.Root) (err error) { live, _, err = projectBytes(root); return err })
	if err == nil && projectRevision(live) != revision {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: "the project changed before the detector range could be aligned; detect again"}}
	}
	if err != nil {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: "the current video tracks could not be checked"}}
	}
	timeline, err := readTimeline(live, p.Check)
	if err != nil {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: err.Error()}}
	}
	if timeline.Width <= 0 || timeline.Height <= 0 {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: errNoClipTiming.Error()}}
	}
	timeline.ops = p.Ops
	file = filepath.ToSlash(filepath.Clean(file))
	layers, cuts := timeline.layers()
	if i := slices.IndexFunc(layers, func(l layerStep) bool { return l.mosaic && l.late }); i >= 0 {
		return []server.MosaicWindow{{Clip: file, Source: file, LateMosaic: layers[i].ID, Reason: fmt.Sprintf("the mosaic %q was "+
			"placed after a cut, so its frames cannot be compared with the clips", layers[i].ID)}}
	}
	if hasSpatialLayer(p.Ops) {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: "a layer changes only a part of the picture; this matte cannot be aligned safely"}}
	}
	var windows []server.MosaicWindow
	for _, clip := range timeline.Clips {
		if clip.Media == "" || clip.Kind != "media" || filepath.ToSlash(filepath.Clean(p.Media[clip.Media].File)) != file {
			continue
		}
		window := server.MosaicWindow{Clip: clip.Path, Source: file, FPS: timeline.FPS, Width: timeline.Width,
			ClipFrom: clip.Start, ClipTo: clip.End, Cuts: cuts}
		sourceFile := p.Media[clip.Media].File
		sourceAspect, probeErr := a.videoDisplayAspect(s.Context(), sourceFile)
		if probeErr != "" {
			window.Reason = "the source dimensions could not be checked against the timeline"
			windows = append(windows, window)
			continue
		}
		timelineAspect := float64(timeline.Width) / float64(timeline.Height)
		if math.Abs(sourceAspect/timelineAspect-1) > 1e-9 {
			window.Reason = "the source and timeline have different aspect ratios, so the matte would not follow Dalcy's fitted picture"
			windows = append(windows, window)
			continue
		}
		if window.Reason = timeline.movedReason(clip); window.Reason != "" {
			windows = append(windows, window)
			continue
		}
		speed, _ := clip.rate() // movedReason refused a varying one
		requestedFromFrame := math.Round(from * float64(timeline.FPS))
		if math.Abs(from*float64(timeline.FPS)-requestedFromFrame) > 1e-6 || float64(clip.In) > requestedFromFrame {
			window.Reason = "the clip starts after the matte's first frame, so the mask would be shifted in time"
			windows = append(windows, window)
			continue
		}
		if speed.P != speed.Q {
			window.Reason = retimedReason(a.videoRate(s.Context(), sourceFile), timeline.FPS, int(requestedFromFrame))
			if window.Reason != "" {
				windows = append(windows, window)
				continue
			}
		}
		// The matte's first and last frames, as source frames of the clip.
		first := int(requestedFromFrame) - clip.In
		last := min(int(math.Ceil(to*float64(timeline.FPS)-1e-6)), clip.Out) - clip.In
		if to <= from || last <= first {
			window.Reason = "the detected range does not cover this clip occurrence"
			windows = append(windows, window)
			continue
		}
		window.FromFrame, window.ToFrame = clip.Start+speed.Frame(first), clip.Start+speed.Frame(last)
		window.Speed, window.Skipped = speed, first
		if speed.P != speed.Q {
			window.MatteSpeed, window.MatteFrom = float64(speed.P)/float64(speed.Q), fmt.Sprintf("%df", first)
		}
		if window.FromFrame < clip.Start || window.ToFrame > clip.End || window.ToFrame <= window.FromFrame {
			window.FromFrame, window.ToFrame = 0, 0
			window.Reason = "the detected range falls outside the active clip frames"
		}
		if window.Reason == "" {
			// An overlap that the cuts remove is not visible, so it does not limit the window.
			shareFrames(&window, slices.DeleteFunc(timeline.overlaps(clip), func(r server.MosaicRange) bool {
				return server.AfterCuts(r.FromFrame, cuts) == server.AfterCuts(r.ToFrame, cuts)
			}), clip)
		}
		if window.Reason == "" {
			window.Layers = appliedLayers(window, layers, timeline.Clips, clip)
		}
		windows = append(windows, window)
	}
	if len(windows) == 0 {
		return []server.MosaicWindow{{Clip: file, Source: file, Reason: "the detected source is not used by an active video clip in this project"}}
	}
	return windows
}

// checkedStep is an op of the project as dalcy check resolved it.
type checkedStep struct {
	Op   string `json:"op"`
	ID   string `json:"id"`
	From int    `json:"from_frame"`
	To   int    `json:"to_frame"`
}

// videoTimeline is a project as its file and dalcy check describe it: the clips of the video tracks, counted before any op,
// and the ops.
type videoTimeline struct {
	FPS    int                  `json:"fps"`
	Width  int                  `json:"width"`
	Height int                  `json:"height"`
	Clips  []mosaicTimelineClip `json:"clips"`
	Steps  []checkedStep        `json:"steps"`
	tracks []timelineTrack
	files  map[string]string // the source file of each media key
	ops    []map[string]any
}

var errNoClipTiming = errors.New("the current project does not expose frame-accurate clip timing")

func readTimeline(project, check []byte) (videoTimeline, error) {
	var t videoTimeline
	var doc struct {
		Media  map[string]string `yaml:"media"`
		Tracks []timelineTrack   `yaml:"tracks"`
		Ops    []map[string]any  `yaml:"ops"`
	}
	if json.Unmarshal(check, &t) != nil || t.FPS <= 0 {
		return t, errNoClipTiming
	}
	if yaml.Unmarshal(project, &doc) != nil {
		return t, errors.New("the current video tracks could not be checked")
	}
	t.tracks, t.files, t.ops = doc.Tracks, doc.Media, doc.Ops
	for key, file := range t.files {
		t.files[key] = filepath.ToSlash(filepath.Clean(file))
	}
	t.Clips = slices.DeleteFunc(t.Clips, func(clip mosaicTimelineClip) bool {
		return clip.Track < 0 || clip.Track >= len(t.tracks) || t.tracks[clip.Track].Kind != "video"
	})
	return t, nil
}

// layerStep is a layer of the project. mattes are the matte files of its mosaics. A late layer follows a cut, so its frames
// do not count like those of the clips.
type layerStep struct {
	checkedStep
	mosaic, late bool
	mosaics      int
	mattes       []matteUse
}

// layers gives the project's layers, and the frames that each range.cut removes, counted before that cut.
func (t videoTimeline) layers() (layers []layerStep, cuts [][2]int) {
	for i, step := range t.Steps {
		switch step.Op {
		case "range.cut":
			cuts = append(cuts, [2]int{step.From, step.To})
		case "layer.add":
			layer := layerStep{checkedStep: step, late: len(cuts) > 0}
			if i < len(t.ops) {
				mosaics := mosaicsOf(t.ops[i], t.FPS)
				layer.mosaics, layer.mosaic = len(mosaics), len(mosaics) > 0
				layer.mattes = slices.DeleteFunc(mosaics, func(m matteUse) bool { return m.file == "" })
			}
			layers = append(layers, layer)
		}
	}
	return layers, cuts
}

// matteUse is the matte of a mosaic: its file, its speed, 1 when it has none, and the source frame of the clip that a
// matte with a speed starts at. A start that cannot be read is -1, which fits no clip.
type matteUse struct {
	file  string
	speed float64
	from  int
}

// mosaicsOf gives the matte of each mosaic of a layer. A mosaic without one has no file.
func mosaicsOf(op map[string]any, fps int) (mosaics []matteUse) {
	effects, _ := op["effects"].([]any)
	for _, effect := range effects {
		fields, _ := effect.(map[string]any)
		value, ok := fields["mosaic"]
		if !ok {
			continue
		}
		for _, key := range []string{"mask", "matte"} {
			fields, _ = value.(map[string]any)
			value = fields[key]
		}
		fields, _ = value.(map[string]any)
		m := matteUse{speed: 1}
		if file, _ := fields["file"].(string); file != "" {
			m.file = filepath.ToSlash(filepath.Clean(file))
		}
		if speed, err := strconv.ParseFloat(fmt.Sprint(fields["speed"]), 64); err == nil {
			m.speed = speed
		}
		if from, set := fields["from"]; set && m.speed != 1 {
			m.from = frameOf(fmt.Sprint(from), fps)
		}
		mosaics = append(mosaics, m)
	}
	return mosaics
}

// frameOf reads a time such as 10f or 1.5s as dalcy does, or gives -1.
func frameOf(text string, fps int) int {
	unit := 1.0
	number, ok := strings.CutSuffix(strings.TrimSpace(text), "f")
	if !ok {
		number, ok = strings.CutSuffix(number, "s")
		unit = float64(fps)
	}
	n, err := strconv.ParseFloat(number, 64)
	if !ok || err != nil || n < 0 || n > math.MaxInt32 {
		return -1
	}
	return int(math.Round(n * unit))
}

// layerOnClip reports whether a layer over the given frames was made for the clip, as far as the frames tell. The mosaic
// of a neighbouring clip reaches into this one during a transition. So a layer belongs to the clip when it covers frames
// that show this clip alone, or when no other clip of the track holds all of it. unclear is a layer that lies only in
// frames that this clip and another both show.
func layerOnClip(layerFrom, layerTo int, clip mosaicTimelineClip, clips []mosaicTimelineClip) (own, unclear bool) {
	from, to := clip.Start, clip.End // the frames that show this clip alone
	heldByOther := false
	for _, other := range clips {
		if other.Path == clip.Path || other.Track != clip.Track || other.End <= clip.Start || other.Start >= clip.End {
			continue
		}
		heldByOther = heldByOther || other.Start <= layerFrom && layerTo <= other.End
		if other.Start > clip.Start {
			to = min(to, other.Start)
		} else {
			from = max(from, other.End)
		}
	}
	if max(from, layerFrom) < min(to, layerTo) {
		return true, false
	}
	held := clip.Start <= layerFrom && layerTo <= clip.End
	return held && !heldByOther, held && heldByOther
}

// appliedLayers gives the project's layers, and marks the mosaics that lie over the window and belong to its clip.
func appliedLayers(window server.MosaicWindow, steps []layerStep, clips []mosaicTimelineClip,
	clip mosaicTimelineClip) []server.AppliedLayer {
	var layers []server.AppliedLayer
	for _, step := range steps {
		layer := server.AppliedLayer{ID: step.ID, FromFrame: step.From, ToFrame: step.To, Mosaic: step.mosaic}
		if layer.Mosaic && step.From < window.ToFrame && window.FromFrame < step.To {
			layer.SameClip, layer.UnclearClip = layerOnClip(step.From, step.To, clip, clips)
		}
		layers = append(layers, layer)
	}
	return layers
}

// timelineTrack is a track of the project file, with the transition and the effects of each clip.
type timelineTrack struct {
	Kind  string `yaml:"kind"`
	Clips []struct {
		Transition struct {
			Kind string `yaml:"kind"`
		} `yaml:"transition"`
		Effects []map[string]any `yaml:"effects"`
		Smooth  bool             `yaml:"smooth"`
	} `yaml:"clips"`
}

// videoRate is a source's nominal frame rate as numerator and denominator, or zero when it is unknown.
func (a *App) videoRate(ctx context.Context, file string) [2]int {
	probe, failed := a.probe(ctx, file)
	var out struct {
		Video struct {
			Num int `json:"rate_num"`
			Den int `json:"rate_den"`
		} `json:"video"`
	}
	if failed != "" || json.Unmarshal(probe, &out) != nil || out.Video.Num <= 0 || out.Video.Den <= 0 {
		return [2]int{}
	}
	return [2]int{out.Video.Num, out.Video.Den}
}

// framesShown is how many program frames show each frame of a source, or 0 when that is not the same whole number for all.
func framesShown(rate [2]int, fps int) int {
	if rate[0] <= 0 || fps*rate[1]%rate[0] != 0 {
		return 0
	}
	return fps * rate[1] / rate[0]
}

// retimedReason says why a matte that starts at the given program frame of the source would not follow it on a clip with a
// changed speed, or "". Matte and picture round to program frames from different starts, so they can be up to one source
// frame apart. The matte's padding covers that for a source with at least 20 frames per second.
func retimedReason(rate [2]int, fps, frame int) string {
	shown := framesShown(rate, fps)
	switch {
	case rate[0] <= 0 || rate[1] <= 0 || fps <= 0 || rate[0]%(fps*rate[1]) == 0:
		return ""
	case shown == 0 && rate[0] < 20*rate[1]:
		return fmt.Sprintf("the clip's speed was changed, and its source has only %.3g frames per second, which do not fit evenly "+
			"into the program's %d, so the matte would not follow the picture", float64(rate[0])/float64(rate[1]), fps)
	case shown > 0 && frame%shown != 0:
		return fmt.Sprintf("the clip's speed was changed, and the matte starts while a frame of the source is still shown; detect "+
			"again from source second %.6g", float64((frame/shown+1)*shown)/float64(fps))
	}
	return ""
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

func hasSpatialLayer(ops []map[string]any) bool {
	for _, op := range ops {
		if op["op"] == "layer.add" {
			if _, ok := op["rect"]; ok {
				return true
			}
			if hasKey(op["effects"], "transform") || hasKey(op["effects"], "crop") {
				return true
			}
		}
	}
	return false
}

// stillTransitions are the transitions that leave both pictures where they are, so that a matte still lies on its
// subject. The others move, scale or smear a picture.
var stillTransitions = strings.Fields(`dissolve scatter fadeblack fadewhite fadegrays fadefast fadeslow distance
	wipeleft wiperight wipeup wipedown wipetl wipetr wipebl wipebr circleopen circleclose circlecrop rectcrop radial
	smoothleft smoothright smoothup smoothdown vertopen vertclose horzopen horzclose diagtl diagtr diagbl diagbr
	hlslice hrslice vuslice vdslice hlwind hrwind vuwind vdwind`)

// shareFrames settles the frames of the window in which another video clip is visible too. In a transition that leaves
// the pictures in place both clips can have their matte. The window ends before any other overlap: the matte's first
// frame is the window's, so the frames after the overlap need a detection of their own.
func shareFrames(window *server.MosaicWindow, overlaps []server.MosaicRange, clip mosaicTimelineClip) {
	from, to := window.FromFrame, window.ToFrame
	for _, r := range overlaps {
		if r.Reason == "" {
			if r.FromFrame, r.ToFrame = max(r.FromFrame, from), min(r.ToFrame, to); r.FromFrame < r.ToFrame {
				window.Shared = append(window.Shared, r)
			}
			continue
		}
		window.Bare = append(window.Bare, r)
		if r.ToFrame > from {
			window.ToFrame = min(window.ToFrame, max(r.FromFrame, from))
		}
	}
	if window.ToFrame > from {
		window.Shared = slices.DeleteFunc(window.Shared, func(r server.MosaicRange) bool { return r.FromFrame >= window.ToFrame })
		for i := range window.Shared {
			window.Shared[i].ToFrame = min(window.Shared[i].ToFrame, window.ToFrame)
		}
		return
	}
	// The overlap is at the window's first frame: a detection must start after it.
	next, speed := from, window.Speed
	for _, r := range window.Bare {
		if r.FromFrame <= from && r.ToFrame > next {
			next, window.Reason = r.ToFrame, r.Reason
		}
	}
	// The first source frame that no frame before next shows.
	if start := speed.Source(next-clip.Start-1) + 1; next < clip.End && clip.In+start < clip.Out {
		window.Reason += fmt.Sprintf("; for the frames from %d on, detect again from source second %.6g",
			clip.Start+speed.Frame(start), float64(clip.In+start)/float64(window.FPS))
	}
	window.FromFrame, window.ToFrame, window.Shared = 0, 0, nil
}

// overlaps gives the frames of the clip in which another video clip is visible too. Those with a Reason cannot have a matte
// that lies on the clip. A title, color or image over the clip, or blended with it, does not move the clip.
func (t videoTimeline) overlaps(clip mosaicTimelineClip) []server.MosaicRange {
	var ranges []server.MosaicRange
	for _, other := range t.Clips {
		r := server.MosaicRange{Clip: other.Path, FromFrame: max(clip.Start, other.Start), ToFrame: min(clip.End, other.End)}
		kind, joined := transitionBetween(t.tracks, clip.Path, other.Path)
		if other.Path == clip.Path || r.FromFrame >= r.ToFrame || !joined && other.Kind != "media" {
			continue
		}
		if !slices.Contains(stillTransitions, kind) {
			r.Reason = "another video clip overlaps this time range, so source coordinates are ambiguous"
			if joined && kind != "" {
				r.Reason = "the " + kind + " transition moves or changes the picture, so the matte would not follow it"
			}
		} else if other.Kind != "media" {
			continue
		}
		ranges = append(ranges, r)
	}
	return ranges
}

// transitionBetween gives the kind of the transition between two neighbouring clips of one track, and whether the clips
// are such neighbours.
func transitionBetween(tracks []timelineTrack, a, b string) (string, bool) {
	trackA, x, okA := clipPlace(a)
	trackB, y, okB := clipPlace(b)
	later := max(x, y)
	if !okA || !okB || trackA != trackB || x-y != 1 && y-x != 1 || trackA >= len(tracks) ||
		later >= len(tracks[trackA].Clips) {
		return "", false
	}
	return tracks[trackA].Clips[later].Transition.Kind, true
}

// clipPlace reads a clip's path, such as tracks[0].clips[2].
func clipPlace(path string) (track, index int, ok bool) {
	trackText, rest, cut := strings.Cut(strings.TrimPrefix(path, "tracks["), "].clips[")
	indexText, suffix := strings.CutSuffix(rest, "]")
	track, trackErr := strconv.Atoi(trackText)
	index, indexErr := strconv.Atoi(indexText)
	return track, index, strings.HasPrefix(path, "tracks[") && cut && suffix && trackErr == nil && indexErr == nil &&
		track >= 0 && index >= 0
}

// stillEffects are the clip effects that leave the picture where it is. The others, transform and stabilize, move it.
var stillEffects = strings.Fields(`opacity color curves lut balance vignette blur sharpen mosaic chroma_key luma_key
	shape_mask video_denoise fade_in fade_out audio_eq hum denoise compress pan pitch`)

// movedReason says why a matte of the source cannot lie on the clip's picture, or "".
func (t videoTimeline) movedReason(clip mosaicTimelineClip) string {
	if slices.ContainsFunc(t.ops, func(op map[string]any) bool { return op["op"] == "clip.level" && op["id"] == clip.ID }) {
		return "the clip is levelled, so source-space detector boxes cannot be aligned safely"
	}
	track, index, ok := clipPlace(clip.Path)
	if !ok || track >= len(t.tracks) || index >= len(t.tracks[track].Clips) {
		return "the clip's spatial effects could not be checked"
	}
	for _, effect := range t.tracks[track].Clips[index].Effects {
		for name := range effect {
			if !slices.Contains(stillEffects, name) {
				return "the clip can be cropped or transformed by its " + name + " effect, so source-space detector boxes cannot be aligned safely"
			}
		}
	}
	if _, constant := clip.rate(); !constant {
		return "the clip's speed varies, and a matte can follow only a constant speed"
	}
	if t.tracks[track].Clips[index].Smooth {
		return "the clip has smooth slow motion, whose added pictures lie between two frames of a matte"
	}
	return ""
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
		a.kickProject(s)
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
