package media

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// docClip is a clip as the project file has it. Its own effects can have mosaics. dalcy plays the matte of such a mosaic
// from the clip's first frame, whatever the clip's in point is, unless the matte has a source: it then follows the media file.
type docClip struct {
	id, file string // file is the clip's media file
	in, out  int    // source frames; out is math.MaxInt32 when the file does not say
	rest     string // every setting of the clip that is not known to leave its picture in its place
	unsped   string // rest without the speed, which a matte with a source follows
	mosaics  []clipMosaic
}

// clipMosaic is one mosaic of a clip. mask is "" for one that covers the whole picture.
type clipMosaic struct {
	mask     string
	bySource bool // the matte has a source
	effect   any
}

// These settings leave each source frame of a clip in its place under the clip's mosaic. The frame check compares media, in
// and out itself, and dalcy plays a clip from its in point with a transition too. A change of any other setting, one that
// dalcy-ui does not know included, counts as moving the picture.
var (
	clipFieldsInPlace  = []string{"id", "media", "in", "out", "at", "audio", "volume", "transition", "seek", "effects"}
	clipEffectsInPlace = []string{"color", "curves", "lut", "balance", "vignette", "blur", "sharpen", "video_denoise", "opacity",
		"fade_in", "fade_out", "transform", // transform moves the mosaic with the picture
		"audio_eq", "hum", "denoise", "compress", "pan", "pitch"}
	mosaicFieldsInPlace = []string{"size", "mask"} // the masks are compared on their own
)

// otherThan gives the fields of m that are not in names.
func otherThan(m map[string]any, names []string) map[string]any {
	m = maps.Clone(m)
	maps.DeleteFunc(m, func(name string, _ any) bool { return slices.Contains(names, name) })
	return m
}

// docClips gives the clips of the project by their path, such as tracks[0].clips[1].
func docClips(doc map[string]any) map[string]docClip {
	media, _ := doc["media"].(map[string]any)
	output, _ := doc["output"].(map[string]any)
	fps, _ := output["fps"].(int)
	ops, _ := doc["ops"].([]any)
	clips := map[string]docClip{}
	for t, track := range tracksOf(doc) {
		list, _ := track["clips"].([]any)
		for i, item := range list {
			fields, _ := item.(map[string]any)
			c := docClip{id: opField(item, "id"), out: math.MaxInt32}
			if file, _ := media[opField(item, "media")].(string); file != "" {
				c.file = filepath.ToSlash(filepath.Clean(file))
			}
			c.in = max(frameOf(opField(item, "in"), fps), 0)
			if out := frameOf(opField(item, "out"), fps); out >= 0 {
				c.out = out
			}
			effects, _ := fields["effects"].([]any)
			rest := []any{otherThan(fields, clipFieldsInPlace)}
			for _, effect := range effects {
				named, _ := effect.(map[string]any)
				if value, ok := named["mosaic"]; ok {
					m := clipMosaic{effect: effect}
					mosaic, _ := value.(map[string]any)
					if mosaic["mask"] != nil {
						m.mask = canon(mosaic["mask"])
						mask, _ := mosaic["mask"].(map[string]any)
						matte, _ := mask["matte"].(map[string]any)
						m.bySource = matte["source"] != nil && len(mask) == 1
					}
					c.mosaics = append(c.mosaics, m)
					if other := otherThan(mosaic, mosaicFieldsInPlace); len(other) > 0 {
						rest = append(rest, other)
					}
				} else if other := otherThan(named, clipEffectsInPlace); len(other) > 0 || named == nil {
					rest = append(rest, effect)
				}
			}
			for _, op := range ops {
				if name := opName(op); c.id != "" && opField(op, "id") == c.id && name != "layer.add" && name != "range.cut" {
					rest = append(rest, op) // such as clip.level, which turns the picture
				}
			}
			c.rest = canon(rest)
			rest[0] = otherThan(fields, append([]string{"speed"}, clipFieldsInPlace...))
			c.unsped = canon(rest)
			clips[fmt.Sprintf("tracks[%d].clips[%d]", t, i)] = c
		}
	}
	return clips
}

// follows reports whether c has a mosaic with mask whose matte follows the source frames of the clip.
func (c docClip) follows(mask string) bool {
	return slices.ContainsFunc(c.mosaics, func(m clipMosaic) bool { return m.mask == mask && m.bySource })
}

func (c docClip) has(mask string) bool {
	return slices.ContainsFunc(c.mosaics, func(m clipMosaic) bool { return m.mask == mask })
}

// label names the clip at path to the user.
func (c docClip) label(path string) string {
	if c.id != "" {
		return fmt.Sprintf("clip %q", c.id)
	}
	return path
}

// framesUnknown reports whether err keeps the frames of the clips in doc unknown. The steps of the ops tell only what a
// range.cut removes, so a check without them is enough for a project without one.
func framesUnknown(doc map[string]any, err error) bool {
	ops, _ := doc["ops"].([]any)
	return err != nil && (!errors.Is(err, errNoSteps) || slices.ContainsFunc(ops, func(op any) bool { return opName(op) == "range.cut" }))
}

// newClipMosaics gives the mosaics on the clips of next whose mask no clip of old had over the same footage.
func newClipMosaics(old, next map[string]docClip) (effects []any) {
	for _, path := range slices.Sorted(maps.Keys(next)) {
		c := next[path]
		for _, m := range c.mosaics {
			known := false
			for _, was := range old {
				known = known || was.has(m.mask) && was.file == c.file && was.in < c.out && c.in < was.out
			}
			if !known {
				effects = append(effects, m.effect)
			}
		}
	}
	return effects
}

// lostOnClips says which frames an edit leaves without the mosaic that their clip had in its own effects.
func lostOnClips(live, liveCheck, edit, editCheck []byte) []string {
	oldDoc, err := decodeProject(live)
	if err != nil {
		return nil // the comparison of the layers says so
	}
	old := docClips(oldDoc)
	if !slices.ContainsFunc(slices.Collect(maps.Values(old)), func(c docClip) bool { return len(c.mosaics) > 0 }) {
		return nil
	}
	newDoc, err := decodeProject(edit)
	before, errBefore := readMosaicProject(live, liveCheck)
	after, errAfter := readMosaicProject(edit, editCheck)
	if err != nil || framesUnknown(oldDoc, errBefore) || framesUnknown(newDoc, errAfter) {
		var labels []string
		for _, path := range slices.Sorted(maps.Keys(old)) {
			if c := old[path]; len(c.mosaics) > 0 {
				labels = append(labels, c.label(path))
			}
		}
		return []string{fmt.Sprintf("dalcy-ui could not check whether this edit leaves the mosaic of %s in its place. Look at it "+
			"before you render.", strings.Join(labels, ", "))}
	}
	if before.FPS != after.FPS {
		return []string{fpsUnchecked(before.FPS, after.FPS)}
	}
	next := docClips(newDoc)
	var notes []string
	seen := map[string]bool{}
	for _, clip := range before.Clips {
		owner := old[clip.Path]
		for _, m := range owner.mosaics {
			key := owner.file + "\n" + m.mask
			if seen[key] {
				continue
			}
			seen[key] = true
			label := owner.label(clip.Path)
			kept := slices.ContainsFunc(after.Clips, func(c mosaicTimelineClip) bool {
				now := next[c.Path]
				return now.file == owner.file && now.has(m.mask)
			})
			for _, where := range lostOf(before, after, old, next, owner.file, m.mask) {
				if kept {
					notes = append(notes, fmt.Sprintf("After this edit the mosaic of %s does not cover %s. Undo the edit, or ask for a new "+
						"detection.", label, where))
				} else {
					notes = append(notes, fmt.Sprintf("This edit removed the mosaic of %s, which covered %s.", label, where))
				}
			}
		}
	}
	return notes
}

// lostOf names the finished frames that show footage of file which a mosaic with mask covered before the edit, and which
// has it no more. Frames that the same clip showed without the mosaic before are left out.
func lostOf(before, after mosaicProject, old, next map[string]docClip, file, mask string) (lost []string) {
	covered, bare := map[string][][2]int{}, map[string][][2]int{} // by clip key, and "" for all clips
	for i, clip := range before.Clips {
		was := old[clip.Path]
		if clip.Media == "" || was.file != file {
			continue
		}
		spans := bare
		if was.has(mask) || was.has("") {
			spans = covered
		}
		for _, key := range []string{before.keys[i], ""} {
			spans[key] = append(spans[key], sourceFrames(clip))
		}
	}
	for i, clip := range after.Clips {
		now := next[clip.Path]
		whole := [][2]int{sourceFrames(clip)}
		if clip.Media == "" || now.file != file || slices.Equal(without(whole, covered[""]), whole) {
			continue
		}
		fits := now.has("") // it covers the whole picture, however the clip plays
		for _, from := range before.Clips {
			was := old[from.Path]
			// The matte plays from the clip's first frame, so it stays in its place while the clip starts at the same source frame
			// and nothing else moves its picture. One with a source stays in its place at any start and speed. dalcy itself
			// refuses a matte that is too short.
			fits = fits || mask != "" && now.has(mask) && was.has(mask) && was.file == file &&
				(from.In == clip.In && from.Speed == clip.Speed && was.rest == now.rest ||
					now.follows(mask) && was.unsped == now.unsped)
		}
		if fits {
			continue
		}
		was, found := bare[after.keys[i]]
		if _, had := covered[after.keys[i]]; !found && !had {
			was = without(bare[""], covered[""])
		}
		if spans := finishedSpans(after, clip, without(whole, was)); len(spans) > 0 {
			lost = append(lost, clip.Path+" in "+strings.Join(spans, ", "))
		}
	}
	return lost
}

// sourceFrames gives the source frames of the clip; a picture that stands still has one.
func sourceFrames(clip mosaicTimelineClip) [2]int {
	return [2]int{clip.In, max(clip.Out, clip.In+1)}
}

// finishedSpans names the frames of the finished program that show the source frames of spans in the clip.
func finishedSpans(p mosaicProject, clip mosaicTimelineClip, sources [][2]int) (spans []string) {
	for _, s := range sources {
		from, to := clip.Start, clip.End // a varying speed does not tell which frames show the span
		if speed, constant := clip.rate(); constant && clip.Out > clip.In {
			from, to = clip.Start+speed.Frame(s[0]-clip.In), min(clip.Start+speed.Frame(s[1]-clip.In), clip.End)
		}
		from, to = server.AfterCuts(from, p.cuts), server.AfterCuts(to, p.cuts)
		if span := server.FrameSpan(from, to, p.FPS); from < to && !slices.Contains(spans, span) {
			spans = append(spans, span)
		}
	}
	return spans
}
