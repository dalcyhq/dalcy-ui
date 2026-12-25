package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/dalcyhq/dalcy-ui/internal/server"
)

// ProposeEdit makes a plan card from the agent's edited copy of the project at path, which can hold changes that no op
// makes, such as a new title. The copy's new and changed ops must pass the checks of a plan with those ops, and refusal,
// which gives why the conversation does not allow them. Nothing but files under .dalcy is written.
func (a *App) ProposeEdit(s *server.Session, revision, path string, refusal func(ops []json.RawMessage) string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	edited, _, err := readOpened(s.Context(), file, projectFile)
	if err != nil {
		return nil, err
	}
	var live []byte
	if err := a.inRoot(func(root *os.Root) (err error) { live, _, err = projectBytes(root); return }); err != nil {
		return nil, err
	}
	switch {
	case projectRevision(live) != revision:
		return nil, errors.New(projectChanged)
	case projectRevision(edited) == revision:
		return nil, errors.New("the edited project file is the same as the project; edit it before you propose it")
	}
	ops, reason := newOps(live, edited)
	if reason != "" {
		return nil, errors.New("the edited project file cannot be compared with the project: " + reason)
	}
	doc, err := decodeProject(live)
	if err != nil {
		return nil, err
	}
	next, err := decodeProject(edited)
	if err != nil {
		return nil, err
	}
	// A mosaic in a clip's own effects is no op, so it is checked here.
	outside := map[string]any{"effects": newClipMosaics(docClips(doc), docClips(next))}
	asked := slices.Clone(ops)
	if hasKey(outside, "mosaic") {
		raw, err := json.Marshal(outside)
		if err != nil {
			return nil, err
		}
		asked = append(asked, raw)
	}
	if msg := refusal(asked); msg != "" {
		return nil, errors.New(msg)
	}
	if matte := detectorMatte(outside); matte != "" {
		return nil, fmt.Errorf("the matte %s is in the effects of a clip whose footage it did not cover before, so dalcy-ui cannot check "+
			"which frames it covers there. Leave it out of that clip, call detect_objects for the clip's frames, and plan the new "+
			"mosaic as a layer.add with propose_plan and ops", matte)
	}
	all, err := opsOf(doc)
	if err != nil {
		return nil, err
	}
	var liveOps []map[string]any
	for _, op := range all {
		if op, ok := op.(map[string]any); ok {
			liveOps = append(liveOps, op)
		}
	}
	if msg := mosaicRefusal(liveOps, ops, true, false); msg != "" {
		return nil, errors.New(msg)
	}
	a.mu.Lock()
	frame := editFrame(live, edited)
	if sel := a.sels[s]; sel != nil && sel.Program != nil {
		frame = *sel.Program
	}
	a.mu.Unlock()
	c, _, msg := a.newCard(s, "agent", "Suggested edit", revision, nil, max(frame, 0), false)
	if c == nil {
		return nil, errors.New(msg)
	}
	a.setCards(s, func() { c.Changes = editChanges(live, edited) })
	return a.runPlan(s, c, fmt.Sprintf(".dalcy/ui/ops/%d.yaml", c.Key), edited, nil, "--candidate")
}

// newOps gives the ops of edited that live does not have at the same place in its order, or why the two files cannot be
// compared.
func newOps(live, edited []byte) ([]json.RawMessage, string) {
	if reason := plainYAML(edited); reason != "" {
		return nil, reason
	}
	var lists [2][]any
	for i, data := range [][]byte{live, edited} {
		doc, err := decodeProject(data)
		if err != nil {
			return nil, err.Error()
		}
		if lists[i], err = opsOf(doc); err != nil {
			return nil, err.Error()
		}
	}
	_, added := unmatched(lists[0], lists[1])
	var ops []json.RawMessage
	for _, i := range added {
		raw, err := json.Marshal(lists[1][i])
		if err != nil {
			return nil, err.Error()
		}
		ops = append(ops, raw)
	}
	return ops, ""
}

// maxOrderCells bounds the memory of unmatched.
const maxOrderCells = 4 << 20

// unmatched compares two lists in order. It gives the places in a and in b of the values outside their longest common
// sequence, so a value that only moved is in both. Lists that differ over too many values count as different there.
func unmatched(a, b []any) (gone, added []int) {
	texts := func(list []any) []string {
		out := make([]string, len(list))
		for i, v := range list {
			out[i] = canon(v)
		}
		return out
	}
	x, y := texts(a), texts(b)
	from := 0
	for from < len(x) && from < len(y) && x[from] == y[from] {
		from++
	}
	endX, endY := len(x), len(y)
	for endX > from && endY > from && x[endX-1] == y[endY-1] {
		endX, endY = endX-1, endY-1
	}
	n, m := endX-from, endY-from
	var best [][]int // the length of the longest common sequence of what is left from here
	if n > 0 && m > 0 && n <= maxOrderCells/m {
		best = make([][]int, n+1)
		for i := range best {
			best[i] = make([]int, m+1)
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if x[from+i] == y[from+j] {
					best[i][j] = best[i+1][j+1] + 1
				} else {
					best[i][j] = max(best[i+1][j], best[i][j+1])
				}
			}
		}
	}
	i, j := 0, 0
	for best != nil && i < n && j < m {
		switch {
		case x[from+i] == y[from+j]:
			i, j = i+1, j+1
		case best[i+1][j] >= best[i][j+1]:
			gone, i = append(gone, from+i), i+1
		default:
			added, j = append(added, from+j), j+1
		}
	}
	for ; i < n; i++ {
		gone = append(gone, from+i)
	}
	for ; j < m; j++ {
		added = append(added, from+j)
	}
	return gone, added
}

// maxChanges is how many changes a card lists.
const maxChanges = 50

// editChanges names what the edit changes, one line for each change.
func editChanges(live, edited []byte) []string {
	before, err := decodeProject(live)
	after, errAfter := decodeProject(edited)
	if err != nil || errAfter != nil {
		return []string{"Changed the project file"}
	}
	if canon(before) == canon(after) { // such as a new comment
		return []string{"Changed the text of the project file only"}
	}
	changes, base := movedClips(before, after)
	if len(changes) > 0 {
		live = []byte(canon(base)) // the other changes are named as if the clips had always been in the new order
	}
	details, summaries := projectChanges(live, edited)
	for i, summary := range summaries {
		if !strings.HasPrefix(details[i], "operation ") { // named below
			changes = append(changes, summary)
		}
	}
	changes = append(changes, opChanges(before, after)...)
	if len(changes) == 0 { // such as a time written in another unit
		changes = []string{"Changed how the project file is written; see Project file changes"}
	}
	if more := len(changes) - maxChanges; more > 0 {
		changes = append(changes[:maxChanges], fmt.Sprintf("%d more changes, listed under Project file changes", more))
	}
	return changes
}

// opChanges names the new, changed, removed and moved ops. Ops run in order and count their times from after the ones
// before them, so a move can change the picture.
func opChanges(before, after map[string]any) (changes []string) {
	old, _ := opsOf(before)
	list, _ := opsOf(after)
	gone, added := unmatched(old, list)
	left := map[string][]int{} // the places in old of the values that may have moved
	for _, i := range gone {
		left[canon(old[i])] = append(left[canon(old[i])], i)
	}
	moved, renamed := map[int]bool{}, map[int]bool{}
	for _, j := range added {
		if from := left[canon(list[j])]; len(from) > 0 {
			moved[from[0]], left[canon(list[j])] = true, from[1:]
			where := "it now runs first"
			if j > 0 {
				where = "it now runs after " + opLabel(list[j-1])
			}
			changes = append(changes, "Moved "+opLabel(list[j])+": "+where)
			continue
		}
		i := slices.IndexFunc(gone, func(i int) bool {
			id := opField(old[i], "id")
			return id != "" && !moved[i] && !renamed[i] && opName(old[i]) == opName(list[j]) && id == opField(list[j], "id")
		})
		if i >= 0 {
			renamed[gone[i]] = true
			changes = append(changes, "Changed "+opLabel(list[j]))
		} else {
			changes = append(changes, "Added "+opLabel(list[j]))
		}
	}
	for _, i := range gone {
		if !moved[i] && !renamed[i] {
			changes = append(changes, "Removed "+opLabel(old[i]))
		}
	}
	return changes
}

// movedClips names the clips that change their place in a track. It gives before with its clips in the new order, too.
func movedClips(before, after map[string]any) (changes []string, base map[string]any) {
	base, err := decodeProject([]byte(canon(before)))
	if err != nil {
		return nil, before
	}
	name := func(clip any) string {
		if id := opField(clip, "id"); id != "" {
			return "id " + id
		}
		return canon(clip)
	}
	old, list := tracksOf(base), tracksOf(after)
	for t := range min(len(old), len(list)) {
		was, _ := old[t]["clips"].([]any)
		now, _ := list[t]["clips"].([]any)
		place := map[string][]int{}
		for i, clip := range was {
			place[name(clip)] = append(place[name(clip)], i)
		}
		var order []int // the old places of the clips that stay, in their new order
		var labels []string
		for _, clip := range now {
			if at := place[name(clip)]; len(at) > 0 {
				order, place[name(clip)] = append(order, at[0]), at[1:]
				labels = append(labels, clipLabel(clip))
			}
		}
		if slices.IsSorted(order) {
			continue
		}
		var clips []any
		for _, i := range order {
			clips = append(clips, was[i])
		}
		for i, clip := range was {
			if !slices.Contains(order, i) {
				clips = append(clips, clip)
			}
		}
		old[t]["clips"] = clips
		track := opField(list[t], "name")
		if track == "" {
			track = fmt.Sprint(t + 1)
		}
		changes = append(changes, shorten(fmt.Sprintf("Changed the order of the clips on track %s to %s", track, strings.Join(labels, ", "))))
	}
	return changes, base
}

// shorten keeps a line of a card readable.
func shorten(line string) string {
	if text := []rune(line); len(text) > 200 {
		return string(text[:199]) + "…"
	}
	return line
}

func clipLabel(clip any) string {
	if id := opField(clip, "id"); id != "" {
		return id
	}
	if media := opField(clip, "media"); media != "" {
		return "a clip of media " + media
	}
	return "a clip without an id"
}

func opField(op any, name string) string {
	m, _ := op.(map[string]any)
	if v, ok := m[name]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

func opLabel(op any) string {
	switch id := opField(op, "id"); opName(op) {
	case "range.cut":
		return "a cut from " + opField(op, "from") + " to " + opField(op, "to")
	case "layer.add":
		return strings.TrimSpace("layer " + id)
	case "clip.level":
		return "the rotation of clip " + id
	default:
		return strings.TrimSpace("operation " + opName(op) + " " + id)
	}
}

// editFrame is the finished program's frame in the middle of the first new or changed clip that has a time of its own, or
// -1. There a title is on the screen, after its fade in.
func editFrame(live, edited []byte) int {
	doc, err := decodeProject(edited)
	old, errOld := decodeProject(live)
	if err != nil || errOld != nil {
		return -1
	}
	output, _ := doc["output"].(map[string]any)
	fps, ok := output["fps"].(int)
	if !ok || fps < 1 {
		return -1
	}
	first := -1
	clips := clipsOf(doc)
	_, added := unmatched(clipsOf(old), clips)
	for _, i := range added {
		clip := clips[i]
		at := frameOf(opField(clip, "at"), fps)
		if at < 0 {
			continue
		}
		if at += max(frameOf(opField(clip, "length"), fps), 0) / 2; first < 0 || at < first {
			first = at
		}
	}
	if first < 0 {
		return -1
	}
	var cuts [][2]int
	ops, _ := opsOf(doc)
	for _, op := range ops {
		from, to := frameOf(opField(op, "from"), fps), frameOf(opField(op, "to"), fps)
		if opName(op) == "range.cut" && from >= 0 && from < to {
			cuts = append(cuts, [2]int{from, to})
		}
	}
	return server.AfterCuts(first, cuts)
}

func clipsOf(doc map[string]any) (clips []any) {
	for _, track := range tracksOf(doc) {
		list, _ := track["clips"].([]any)
		clips = append(clips, list...)
	}
	return clips
}

// tracksOf gives the project's tracks; one that is no mapping is an empty one.
func tracksOf(doc map[string]any) []map[string]any {
	list, _ := doc["tracks"].([]any)
	tracks := make([]map[string]any, len(list))
	for i, track := range list {
		if tracks[i], _ = track.(map[string]any); tracks[i] == nil {
			tracks[i] = map[string]any{}
		}
	}
	return tracks
}

// saveAppliedPlan records what the card's edit changes in the list of applied changes, as a direct edit does. A plan
// from ops needs none: the project's ops name its changes.
func saveAppliedPlan(root *os.Root, c *Card, live []byte) error {
	if len(c.Changes) == 0 || len(c.Project) != 2 || projectRevision([]byte(c.Project[1])) != c.Candidate {
		return nil
	}
	return saveApplied(root, live, []byte(c.Project[1]))
}
