package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// mosaicProject is what decides where the mosaics of a project lie.
type mosaicProject struct {
	videoTimeline
	mattes []matteLayer
	cuts   [][2]int
	keys   []string // of the clips
}

// matteLayer is one matte of a layer; a layer with several mosaics has one for each.
type matteLayer struct {
	layerStep
	matteUse
}

var errNoSteps = errors.New("dalcy check gives no frame-accurate steps")

func readMosaicProject(data, check []byte) (mosaicProject, error) {
	t, err := readTimeline(data, check)
	if err == nil && len(t.Steps) != len(t.ops) {
		err = errNoSteps
	}
	p := mosaicProject{videoTimeline: t, keys: clipKeys(t)}
	layers, cuts := t.layers()
	p.cuts = cuts
	for _, layer := range layers {
		for _, matte := range layer.mattes {
			p.mattes = append(p.mattes, matteLayer{layer, matte})
		}
	}
	return p, err
}

// clipKeys names each clip so that it can be found again after an edit. Equal clips without an ID are numbered, and when
// an edit changes how many there are, none of them is found.
func clipKeys(t videoTimeline) []string {
	keys, count, nth := make([]string, len(t.Clips)), map[string]int{}, map[string]int{}
	for i, clip := range t.Clips {
		if keys[i] = "id " + clip.ID; clip.ID == "" {
			keys[i] = fmt.Sprintf("%s %d %d", t.files[clip.Media], clip.In, clip.Out)
		}
		count[keys[i]]++
	}
	for i, key := range keys {
		nth[key]++
		keys[i] = fmt.Sprintf("%s, %d of %d", key, nth[key], count[key])
	}
	return keys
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
		for i, clip := range p.Clips {
			if clip.Media == "" || layer.From < clip.Start || layer.From >= clip.End || on != nil && clip.Start <= on.Start {
				continue
			}
			if own, _ := layerOnClip(layer.From, layer.To, clip, p.Clips); own {
				on = &p.Clips[i]
			}
		}
		if on != nil && !layer.late {
			start := layer.from
			if layer.speed == 1 {
				start = layer.From - on.Start
			}
			starts[layer.file] = matteStart{file: p.files[on.Media], frame: on.In + start}
		}
	}
	return starts
}

// covered gives the source frames of the clip on which the matte lies in its place.
func (p mosaicProject) covered(matte string, start matteStart, clip mosaicTimelineClip) [][2]int {
	if p.movedReason(clip) != "" {
		return nil
	}
	var on, moved [][2]int
	speed, _ := clip.rate()          // movedReason refused a varying one
	skipped := start.frame - clip.In // the clip's source frames before the matte's first one
	rate := float64(speed.P) / float64(speed.Q)
	for _, l := range p.mattes {
		from, to := max(l.From, clip.Start), min(l.To, clip.End)
		if l.file != matte || l.late || from >= to || l.From-clip.Start != speed.Frame(skipped) || l.speed != rate ||
			rate != 1 && l.from != skipped {
			continue
		}
		// Only a source frame that has the matte whenever it shows is covered, so one that also shows before the layer or
		// after it is not.
		first, last := 0, speed.Source(to-clip.Start)
		if from > clip.Start {
			first = speed.Source(from-clip.Start-1) + 1
		}
		on = append(on, [2]int{clip.In + max(first, skipped), min(clip.In+last, clip.Out)})
	}
	for _, r := range p.overlaps(clip) {
		if r.Reason != "" {
			moved = append(moved, [2]int{clip.In + speed.Source(r.FromFrame-clip.Start),
				clip.In + speed.Source(r.ToFrame-clip.Start-1) + 1})
		}
	}
	return without(on, moved)
}

// without takes the frames of gone out of spans.
func without(spans, gone [][2]int) [][2]int {
	for _, g := range gone {
		var rest [][2]int
		for _, s := range spans {
			for _, part := range [][2]int{{s[0], min(s[1], g[0])}, {max(s[0], g[1]), s[1]}} {
				if part[0] < part[1] {
					rest = append(rest, part)
				}
			}
		}
		spans = rest
	}
	return spans
}

// uncoveredBy says which frames an edit from before to after leaves without the mosaic that their clip had.
func uncoveredBy(before, after mosaicProject) []string {
	var notes []string
	starts, seen := before.starts(), map[string]bool{}
	for _, layer := range before.mattes {
		if seen[layer.file] {
			continue
		}
		seen[layer.file] = true
		start, known := starts[layer.file]
		kept := slices.ContainsFunc(after.mattes, func(l matteLayer) bool { return l.file == layer.file })
		late := slices.ContainsFunc(after.mattes, func(l matteLayer) bool { return l.file == layer.file && l.late })
		const unchecked = "dalcy-ui could not check whether the mosaic %q still covers its subject, because it %s. Look at it before you render."
		switch {
		case !known && !kept:
			notes = append(notes, fmt.Sprintf("This edit removed the mosaic %q.", layer.ID))
		case !known && !layer.late:
			notes = append(notes, fmt.Sprintf(unchecked, layer.ID, "lies only in a transition, where two clips are visible"))
		case !known || late:
			notes = append(notes, fmt.Sprintf(unchecked, layer.ID, "follows a cut"))
		default:
			for _, where := range lostFrames(before, after, layer.file, start) {
				if kept {
					notes = append(notes, fmt.Sprintf("After this edit the mosaic %q does not cover %s. Undo the edit, or ask for a new "+
						"detection.", layer.ID, where))
				} else {
					notes = append(notes, fmt.Sprintf("This edit removed the mosaic %q, which covered %s.", layer.ID, where))
				}
			}
		}
	}
	return notes
}

// lostFrames names, for each clip of the matte's source, the finished frames that the edit leaves without the matte. The
// frames that the same clip showed without it before are left out; a frame that a cut hid was not shown. For a clip that
// the edit made or changed beyond recognition, those are the source frames that no clip had covered.
func lostFrames(before, after mosaicProject, matte string, start matteStart) []string {
	covered, bare := map[string][][2]int{}, map[string][][2]int{} // by clip key, and "" for all clips
	for i, clip := range before.Clips {
		if clip.Media == "" || before.files[clip.Media] != start.file {
			continue
		}
		on := before.covered(matte, start, clip)
		off := without([][2]int{{clip.In, clip.Out}}, on)
		if speed, constant := clip.rate(); constant {
			for k := range clip.Out - clip.In { // leave out the source frames that a cut hid, not those that the speed skips
				from, to := clip.Start+speed.Frame(k), clip.Start+speed.Frame(k+1)
				if from < to && server.AfterCuts(from, before.cuts) == server.AfterCuts(to, before.cuts) {
					off = without(off, [][2]int{{clip.In + k, clip.In + k + 1}})
				}
			}
		}
		for _, key := range []string{before.keys[i], ""} {
			covered[key], bare[key] = append(covered[key], on...), append(bare[key], off...)
		}
	}
	var lost []string
	for i, clip := range after.Clips {
		whole := [][2]int{{clip.In, clip.Out}}
		if clip.Media == "" || after.files[clip.Media] != start.file || slices.Equal(without(whole, covered[""]), whole) {
			continue
		}
		was, found := bare[after.keys[i]]
		if !found {
			was = without(bare[""], covered[""])
		}
		if spans := finishedSpans(after, clip, without(without(whole, after.covered(matte, start, clip)), was)); len(spans) > 0 {
			lost = append(lost, clip.Path+" in "+strings.Join(spans, ", "))
		}
	}
	return lost
}

// uncoveredNotes compares the mosaics of the live project with those of an edit of it. A layer in settled was compared
// with its one replacement, so it is left out, unless it has more mosaics than that one can stand for.
func uncoveredNotes(live, liveCheck, edit, editCheck []byte, settled ...string) []string {
	notes := lostOnClips(live, liveCheck, edit, editCheck)
	for _, note := range uncoveredLayers(live, liveCheck, edit, editCheck, settled...) {
		if !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	return notes
}

const mosaicsUnchecked = "dalcy-ui could not check whether the mosaics still cover their clips. Look at them before you render."

func fpsUnchecked(before, after int) string {
	return fmt.Sprintf("This edit changes the frame rate from %d to %d, so dalcy-ui could not check whether the mosaics "+
		"still cover their clips. Look at them before you render.", before, after)
}

// uncoveredLayers is the part of uncoveredNotes for the mosaics of the ops.
func uncoveredLayers(live, liveCheck, edit, editCheck []byte, settled ...string) []string {
	if project, err := decodeProject(live); err == nil && !hasKey(project, "matte") {
		return nil
	}
	before, err := readMosaicProject(live, liveCheck)
	before.mattes = slices.DeleteFunc(before.mattes, func(l matteLayer) bool {
		return l.mosaics == 1 && slices.Contains(settled, l.ID)
	})
	if err == nil && len(before.mattes) == 0 {
		return nil
	}
	after, errAfter := readMosaicProject(edit, editCheck)
	if err != nil || errAfter != nil {
		return []string{mosaicsUnchecked}
	}
	if before.FPS != after.FPS {
		return []string{fpsUnchecked(before.FPS, after.FPS)}
	}
	var notes []string
	for _, note := range uncoveredBy(before, after) {
		if !slices.Contains(notes, note) { // two mosaics of one layer can lose the same frames
			notes = append(notes, note)
		}
	}
	return notes
}

// matteChangeDiagnostic returns why cand adds or changes a layer with a matte, changes a cut before one, or changes the
// frame rate under one. A layer with a matte may be removed.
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
	fps := func(project map[string]any) string {
		output, _ := project["output"].(map[string]any)
		return canon(output["fps"])
	}
	old, kept := layers(baseOps), layers(candOps)
	if len(kept) > 0 && fps(b) != fps(c) {
		return "the frame rate cannot change while a layer has a matte, because the matte would no longer follow the picture; " +
			"keep the frame rate, or remove the layer first and detect again"
	}
	for _, layer := range kept {
		i := slices.Index(old, layer)
		if i < 0 {
			return prefix + "use propose_plan for that change"
		}
		old = old[i+1:]
	}
	return ""
}

// mosaicRefusal returns why a plan with these ops may not go ahead. Without checked, a mosaic may change only its block
// size, and no layer may get a detector's matte, because nothing compared its frames with the detection. With checked the
// agent package has compared each mosaic of the plan, and only another kind of layer may not replace one.
func mosaicRefusal(live []map[string]any, ops []json.RawMessage, replace, checked bool) string {
	for _, op := range layerAdds(ops) {
		if checked && len(mosaicsOf(op, 0)) > 0 {
			continue
		}
		i := slices.IndexFunc(live, func(old map[string]any) bool {
			return replace && op["id"] != nil && opName(old) == "layer.add" && old["id"] == op["id"]
		})
		if i >= 0 && canon(anyBlockSize(live[i])) == canon(anyBlockSize(op)) {
			continue
		}
		if i >= 0 {
			if len(mosaicsOf(live[i], 0)) > 0 {
				return fmt.Sprintf("The layer %q is a mosaic, and this plan would remove it or change where it lies. Give the new layer an "+
					"id that the project does not have, and leave replace out. To change the block size, repeat the layer and change only size. To cover "+
					"other frames, run a new detection. To remove the mosaic, edit the project file; dalcy-ui then names the "+
					"frames that lose it.", op["id"])
			}
		}
		if matte := detectorMatte(op); matte != "" {
			return fmt.Sprintf("The matte %s is not from a detection that is waiting for a plan, so dalcy-ui cannot check which "+
				"frames it covers. Call detect_objects again and plan with the matte and the windows it returns.", matte)
		}
	}
	return ""
}

// detectorMatte gives a matte of the layer's mosaics that a detection of dalcy-ui made, or "".
func detectorMatte(layer map[string]any) string {
	for _, m := range mosaicsOf(layer, 0) {
		if strings.Contains("/"+m.file, "/.dalcy/ui/analysis/") {
			return m.file
		}
	}
	return ""
}

// layerAdds reads the layers that ops add as dalcy reads them: the case of a field's name does not matter. An op that
// dalcy refuses is left out.
func layerAdds(ops []json.RawMessage) (layers []map[string]any) {
	for _, raw := range ops {
		var op struct {
			Op, ID   string
			From, To any
			Rect     any
			Effects  []map[string]any
		}
		if json.Unmarshal(raw, &op) != nil || op.Op != "layer.add" {
			continue
		}
		layer, effects := map[string]any{"op": op.Op}, []any{}
		for _, effect := range op.Effects {
			effects = append(effects, effect)
		}
		layer["effects"] = effects
		for name, value := range map[string]any{"from": op.From, "to": op.To, "rect": op.Rect} {
			if value != nil {
				layer[name] = value
			}
		}
		if op.ID != "" {
			layer["id"] = op.ID
		}
		layers = append(layers, layer)
	}
	return layers
}

// anyBlockSize is a copy of the layer without the block sizes of its mosaics.
func anyBlockSize(op map[string]any) map[string]any {
	op = maps.Clone(op)
	effects, _ := op["effects"].([]any)
	effects = slices.Clone(effects)
	for i, effect := range effects {
		fields, _ := effect.(map[string]any)
		if mosaic, ok := fields["mosaic"].(map[string]any); ok {
			fields, mosaic = maps.Clone(fields), maps.Clone(mosaic)
			delete(mosaic, "size")
			fields["mosaic"] = mosaic
			effects[i] = fields
		}
	}
	op["effects"] = effects
	return op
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
