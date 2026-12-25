package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// mosaicProject is what decides where the mosaics of a project lie: its clips, its layers with a matte and its cuts.
type mosaicProject struct {
	fps    int
	clips  []mosaicTimelineClip // the clips of the video tracks
	files  map[string]string    // the source file of each media key
	tracks []timelineTrack
	level  map[string]bool // the IDs of levelled clips
	data   []byte
	mattes []matteLayer
	cuts   [][2]int // the frames each range.cut removes, counted before that cut
}

// matteLayer is a mosaic with a matte. Its frames count the program before any cut, unless late says it follows one.
type matteLayer struct {
	id, matte string
	from, to  int
	late      bool
}

func readMosaicProject(data, check []byte) (mosaicProject, error) {
	p := mosaicProject{data: data, files: map[string]string{}, level: map[string]bool{}}
	var doc struct {
		Media  map[string]string `yaml:"media"`
		Tracks []timelineTrack   `yaml:"tracks"`
		Ops    []map[string]any  `yaml:"ops"`
	}
	var checked struct {
		FPS   int                  `json:"fps"`
		Clips []mosaicTimelineClip `json:"clips"`
		Steps []checkedStep        `json:"steps"`
	}
	if err := errors.Join(yaml.Unmarshal(data, &doc), json.Unmarshal(check, &checked)); err != nil {
		return p, err
	}
	if checked.FPS <= 0 || len(checked.Steps) != len(doc.Ops) {
		return p, errors.New("dalcy check gives no frame-accurate steps")
	}
	p.fps, p.tracks = checked.FPS, doc.Tracks
	for key, file := range doc.Media {
		p.files[key] = filepath.ToSlash(filepath.Clean(file))
	}
	for _, clip := range checked.Clips {
		if clip.Track >= 0 && clip.Track < len(p.tracks) && p.tracks[clip.Track].Kind == "video" {
			p.clips = append(p.clips, clip)
		}
	}
	for i, step := range checked.Steps {
		switch step.Op {
		case "range.cut":
			p.cuts = append(p.cuts, [2]int{step.From, step.To})
		case "clip.level":
			p.level[step.ID] = true
		case "layer.add":
			if matte := mosaicMatte(doc.Ops[i]); matte != "" {
				p.mattes = append(p.mattes, matteLayer{id: step.ID, matte: matte, from: step.From, to: step.To, late: len(p.cuts) > 0})
			}
		}
	}
	return p, nil
}

// mosaicMatte gives the matte file of a layer's mosaic, or "".
func mosaicMatte(op any) string {
	var layer struct {
		Op      string `yaml:"op"`
		Effects []struct {
			Mosaic struct {
				Mask struct {
					Matte struct {
						File string `yaml:"file"`
					} `yaml:"matte"`
				} `yaml:"mask"`
			} `yaml:"mosaic"`
		} `yaml:"effects"`
	}
	if yaml.Unmarshal([]byte(canon(op)), &layer) != nil || layer.Op != "layer.add" {
		return ""
	}
	for _, effect := range layer.Effects {
		if file := effect.Mosaic.Mask.Matte.File; file != "" {
			return filepath.ToSlash(filepath.Clean(file))
		}
	}
	return ""
}

// matteStart says which source file a matte was made from, and the source frame of its first picture.
type matteStart struct {
	file  string
	frame int
}

// starts reads from the layers where each matte starts in its source. The layer starts on the clip it was made for. A
// matte is left out when its layers do not tell that clip.
func (p mosaicProject) starts() map[string]matteStart {
	starts := map[string]matteStart{}
	for _, layer := range p.mattes {
		var on *mosaicTimelineClip
		for i, clip := range p.clips {
			if clip.Media == "" || layer.from < clip.Start || layer.from >= clip.End || on != nil && clip.Start <= on.Start {
				continue
			}
			if own, _ := layerOnClip(layer.from, layer.to, clip, p.clips); own {
				on = &p.clips[i]
			}
		}
		if on != nil && !layer.late {
			starts[layer.matte] = matteStart{file: p.files[on.Media], frame: on.In + layer.from - on.Start}
		}
	}
	return starts
}

// covers reports whether the matte lies on its own source frame at the program frame of the clip, which does not move
// there. still is whether the clip itself leaves its picture in place.
func (p mosaicProject) covers(matte string, start matteStart, clip mosaicTimelineClip, still bool, frame int) bool {
	on := slices.ContainsFunc(p.mattes, func(l matteLayer) bool {
		return l.matte == matte && !l.late && l.from <= frame && frame < l.to &&
			start.frame+frame-l.from == clip.In+frame-clip.Start
	})
	return on && still && !slices.ContainsFunc(p.clips, func(other mosaicTimelineClip) bool {
		if other.Path == clip.Path || frame < other.Start || frame >= other.End {
			return false
		}
		kind, joined := transitionBetween(p.tracks, clip.Path, other.Path)
		return movesClip(kind, joined, other)
	})
}

func (p mosaicProject) still(clip mosaicTimelineClip) bool {
	return !p.level[clip.ID] && (clip.Speed == "" || clip.Speed == "1/1") && clipSpatialReason(p.data, clip.Path) == ""
}

// final gives the frame of the finished program, or false when a cut removes it.
func (p mosaicProject) final(frame int) (int, bool) {
	for _, cut := range p.cuts {
		if cut[0] <= frame && frame < cut[1] {
			return 0, false
		}
		if frame >= cut[1] {
			frame -= cut[1] - cut[0]
		}
	}
	return frame, true
}

func clipKey(clip mosaicTimelineClip, file string) string {
	if clip.ID != "" {
		return "id " + clip.ID
	}
	return fmt.Sprintf("%s %d %d", file, clip.In, clip.Out)
}

// uncoveredBy says which frames an edit from before to after leaves without the mosaic that their clip had. Frames that
// had none before the edit are left out.
func uncoveredBy(before, after mosaicProject) []string {
	type place struct {
		clip  string
		frame int // of the source
	}
	var notes []string
	starts := before.starts()
	seen := map[string]bool{}
	for _, layer := range before.mattes {
		start, known := starts[layer.matte]
		if seen[layer.matte] {
			continue
		}
		seen[layer.matte] = true
		if !known && !slices.ContainsFunc(after.mattes, func(l matteLayer) bool { return l.matte == layer.matte }) {
			notes = append(notes, fmt.Sprintf("This edit removed the mosaic %q.", layer.id))
			continue
		}
		if !known && !layer.late {
			notes = append(notes, fmt.Sprintf("dalcy-ui could not check whether the mosaic %q still covers its subject, because it "+
				"lies only in a transition, where two clips are visible. Look at it before you render.", layer.id))
			continue
		}
		if !known || slices.ContainsFunc(after.mattes, func(l matteLayer) bool { return l.matte == layer.matte && l.late }) {
			notes = append(notes, fmt.Sprintf("dalcy-ui could not check whether the mosaic %q still covers its subject, because it "+
				"follows a cut. Look at it before you render.", layer.id))
			continue
		}
		covered, bare, bareAt := map[int]bool{}, map[int]bool{}, map[place]bool{}
		for _, clip := range before.clips {
			if file := before.files[clip.Media]; clip.Media != "" && file == start.file {
				still := before.still(clip)
				for f := clip.Start; f < clip.End; f++ {
					source := clip.In + f - clip.Start
					if before.covers(layer.matte, start, clip, still, f) {
						covered[source] = true
					} else {
						bare[source], bareAt[place{clipKey(clip, file), source}] = true, true
					}
				}
			}
		}
		for _, clip := range after.clips {
			file := after.files[clip.Media]
			if clip.Media == "" || file != start.file {
				continue
			}
			related, still := false, after.still(clip)
			var spans [][2]int
			for f := clip.Start; f < clip.End; f++ {
				source := clip.In + f - clip.Start
				related = related || covered[source]
				if after.covers(layer.matte, start, clip, still, f) || bareAt[place{clipKey(clip, file), source}] ||
					bare[source] && !covered[source] {
					continue
				}
				at, shown := after.final(f)
				if !shown {
					continue
				}
				if n := len(spans); n > 0 && spans[n-1][1] == at {
					spans[n-1][1]++
				} else {
					spans = append(spans, [2]int{at, at + 1})
				}
			}
			if !related || len(spans) == 0 {
				continue
			}
			texts := make([]string, len(spans))
			for i, s := range spans {
				texts[i] = fmt.Sprintf("%d–%d (%.2f–%.2f s)", s[0], s[1], float64(s[0])/float64(after.fps), float64(s[1])/float64(after.fps))
			}
			where := clip.Path + " in program frames " + strings.Join(texts, ", ")
			if !slices.ContainsFunc(after.mattes, func(l matteLayer) bool { return l.matte == layer.matte }) {
				notes = append(notes, fmt.Sprintf("This edit removed the mosaic %q, which covered %s.", layer.id, where))
				continue
			}
			notes = append(notes, fmt.Sprintf("After this edit the mosaic %q does not cover %s. Undo the edit, or ask for a new "+
				"detection.", layer.id, where))
		}
	}
	return notes
}

// uncoveredNotes compares the mosaics of the live project with those of an edit of it.
func uncoveredNotes(live, liveCheck, edit, editCheck []byte) []string {
	if !strings.Contains(string(live), "matte") {
		return nil
	}
	before, err := readMosaicProject(live, liveCheck)
	if err == nil && len(before.mattes) == 0 {
		return nil
	}
	after, errAfter := readMosaicProject(edit, editCheck)
	if err != nil || errAfter != nil {
		return []string{"dalcy-ui could not check whether the mosaics still cover their clips. Look at them before you render."}
	}
	if before.fps != after.fps {
		return []string{fmt.Sprintf("This edit changes the frame rate from %d to %d, so dalcy-ui could not check whether the mosaics "+
			"still cover their clips. Look at them before you render.", before.fps, after.fps)}
	}
	return uncoveredBy(before, after)
}

// matteChangeDiagnostic returns why cand adds or changes a layer with a matte, or changes a cut before one. A layer with
// a matte may be removed.
func matteChangeDiagnostic(base, cand []byte) string {
	const prefix = "without review, an edit after an object detection may remove a layer with a matte but not add or change one; "
	if reason := plainYAML(cand); reason != "" {
		return prefix + reason
	}
	b, baseErr := decodeProject(base)
	c, candErr := decodeProject(cand)
	if baseErr != nil || candErr != nil {
		return prefix + "a project file could not be read"
	}
	baseOps, baseErr := opsOf(b)
	candOps, candErr := opsOf(c)
	if baseErr != nil || candErr != nil {
		return prefix + "ops must be a list"
	}
	// Each layer is compared together with the cuts before it, which decide the frames it lies on.
	layers := func(ops []any) []string {
		var out []string
		cuts := ""
		for _, op := range ops {
			text := canon(op)
			if opName(op) == "range.cut" {
				cuts += text
			} else if opName(op) == "layer.add" && hasKey(op, "matte") {
				out = append(out, cuts+"\n"+text)
			}
		}
		return out
	}
	old := layers(baseOps)
	for _, layer := range layers(candOps) {
		i := slices.Index(old, layer)
		if i < 0 {
			return prefix + "use propose_plan for that change"
		}
		old = old[i+1:]
	}
	return ""
}

func hasKey(value any, key string) bool {
	switch value := value.(type) {
	case map[string]any:
		for k, nested := range value {
			if k == key || hasKey(nested, key) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(value, func(item any) bool { return hasKey(item, key) })
	}
	return false
}
