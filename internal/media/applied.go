package media

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

const appliedFile = ".dalcy/ui/applied-edits.json"

type appliedHistory struct {
	Base             string   `json:"base"`
	Revision         string   `json:"revision"`
	Committed        bool     `json:"committed"`
	Earlier          []string `json:"earlier"`
	Added            []string `json:"added"`
	EarlierOps       []int    `json:"earlier_ops"`
	AddedOps         []int    `json:"added_ops"`
	EarlierSummaries []string `json:"earlier_summaries,omitempty"`
	AddedSummaries   []string `json:"added_summaries,omitempty"`
	EarlierGroups    []int    `json:"earlier_groups,omitempty"`
	AddedGroups      []int    `json:"added_groups,omitempty"`
}

// appliedAt gives the applied edits of a revision from the history b, which holds the last apply: the revision before
// it and the one it made. The revision before it has the edits up to then, so undoing the last apply undoes the list
// too, and an interrupted project replacement shows the right side. Any other revision, saved by another program, has
// the newest edits.
func appliedAt(b []byte, revision string) ([]string, []int, []string, []int) {
	var h appliedHistory
	if json.Unmarshal(b, &h) != nil {
		return nil, nil, nil, nil
	}
	if revision == h.Base {
		return h.Earlier, h.EarlierOps, h.EarlierSummaries, historyGroups(h.EarlierGroups, len(h.Earlier), 0)
	}
	if revision == h.Revision || h.Committed {
		groups := append(historyGroups(h.EarlierGroups, len(h.Earlier), 0),
			historyGroups(h.AddedGroups, len(h.Added), len(h.Earlier))...)
		return append(h.Earlier, h.Added...), append(h.EarlierOps, h.AddedOps...),
			append(padSummaries(h.EarlierSummaries, len(h.Earlier)), h.AddedSummaries...), groups
	}
	return nil, nil, nil, nil
}

// historyGroups gives old history entries distinct groups because their apply boundaries were not recorded.
func historyGroups(groups []int, n, start int) []int {
	out := make([]int, n)
	copy(out, groups)
	next := start
	for _, group := range out[:min(len(groups), n)] {
		next = max(next, group+1)
	}
	for i := len(groups); i < n; i++ {
		out[i] = next
		next++
	}
	return out
}

func padSummaries(s []string, n int) []string {
	out := make([]string, n)
	copy(out, s)
	return out
}

func saveApplied(root *os.Root, before, after []byte) error {
	base, revision := projectRevision(before), projectRevision(after)
	hist, _, _ := readRegular(context.Background(), root, appliedFile, 0) // an unreadable history starts again
	earlier, earlierOps, earlierSummaries, earlierGroups := appliedAt(hist, base)
	added, summaries := projectChanges(before, after)
	var doc struct {
		Ops []yaml.Node `yaml:"ops"`
	}
	_ = yaml.Unmarshal(after, &doc)
	addedOps := make([]int, len(added))
	for i := range addedOps {
		addedOps[i] = len(doc.Ops)
	}
	group := 0
	for _, prior := range earlierGroups {
		group = max(group, prior+1)
	}
	addedGroups := make([]int, len(added))
	for i := range addedGroups {
		addedGroups[i] = group
	}
	h := appliedHistory{Base: base, Revision: revision, Earlier: earlier, EarlierOps: earlierOps, Added: added, AddedOps: addedOps,
		EarlierSummaries: padSummaries(earlierSummaries, len(earlier)), AddedSummaries: summaries,
		EarlierGroups: earlierGroups, AddedGroups: addedGroups}
	return writeApplied(root, h)
}

func commitApplied(root *os.Root, revision string) error {
	b, _, err := readRegular(context.Background(), root, appliedFile, 0)
	var h appliedHistory
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &h); err != nil {
		return err
	}
	if h.Revision != revision {
		return errProjectChanged
	}
	h.Committed = true
	return writeApplied(root, h)
}

func writeApplied(root *os.Root, h appliedHistory) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if err := root.MkdirAll(".dalcy/ui", 0700); err != nil {
		return err
	}
	temp := ".dalcy/ui/applied-edits-" + rand.Text()
	f, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(temp) }()
	_, err = f.Write(b)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return root.Rename(temp, appliedFile)
}

func projectChanges(before, after []byte) ([]string, []string) {
	var old, next yaml.Node
	if yaml.Unmarshal(before, &old) != nil || yaml.Unmarshal(after, &next) != nil || len(old.Content) == 0 || len(next.Content) == 0 {
		return []string{"Project settings changed"}, []string{"Changed project"}
	}
	changes := changeList{root: next.Content[0], oldRoot: old.Content[0]}
	compareNodes(old.Content[0], next.Content[0], "", &changes)
	return changes.details, changes.summaries
}

type changeList struct {
	details, summaries []string
	root, oldRoot      *yaml.Node
}

func (c *changeList) add(path string, old, next *yaml.Node) {
	c.details = append(c.details, describeChange(path, old, next))
	summary := []rune(summarizeChange(path, old, next, c.oldRoot, c.root))
	if len(summary) > 80 {
		summary = append(summary[:79], '…')
	}
	c.summaries = append(c.summaries, string(summary))
}

func compareNodes(old, next *yaml.Node, path string, changes *changeList) {
	if strings.HasSuffix(path, ", effects") && (old == nil || next == nil) {
		var effects []*yaml.Node
		if old == nil && next.Kind == yaml.SequenceNode {
			effects = next.Content
		}
		if next == nil && old.Kind == yaml.SequenceNode {
			effects = old.Content
		}
		if effects != nil {
			for i, effect := range effects {
				name := fmt.Sprintf("%s %d", path, i+1)
				if old == nil {
					changes.add(name, nil, effect)
				} else {
					changes.add(name, effect, nil)
				}
			}
			return
		}
	}
	if old == nil || next == nil || old.Kind != next.Kind {
		changes.add(path, old, next)
		return
	}
	switch old.Kind {
	case yaml.MappingNode:
		keys := make(map[string]*yaml.Node, len(next.Content)/2)
		for i := 0; i+1 < len(next.Content); i += 2 {
			keys[next.Content[i].Value] = next.Content[i+1]
		}
		seen := make(map[string]struct{}, len(old.Content)/2)
		for i := 0; i+1 < len(old.Content); i += 2 {
			key := old.Content[i].Value
			if path == "" && key == "ops" {
				compareOpsWithSummary(old.Content[i+1], keys[key], changes)
				seen[key] = struct{}{}
				continue
			}
			seen[key] = struct{}{}
			compareNodes(old.Content[i+1], keys[key], childPath(path, key), changes)
		}
		for i := 0; i+1 < len(next.Content); i += 2 {
			key := next.Content[i].Value
			if path == "" && key == "ops" {
				continue
			}
			if _, ok := seen[key]; !ok {
				compareNodes(nil, next.Content[i+1], childPath(path, key), changes)
			}
		}
	case yaml.SequenceNode:
		count := max(len(old.Content), len(next.Content))
		for i := 0; i < count; i++ {
			var a, b *yaml.Node
			if i < len(old.Content) {
				a = old.Content[i]
			}
			if i < len(next.Content) {
				b = next.Content[i]
			}
			compareNodes(a, b, fmt.Sprintf("%s %d", path, i+1), changes)
		}
	default:
		equal, timed := sameTime(old.Value, next.Value, changes)
		if (timed && !equal) || (!timed && (old.Tag != next.Tag || old.Value != next.Value)) {
			changes.add(path, old, next)
		}
	}
}

func sameTime(a, b string, changes *changeList) (bool, bool) {
	before, ok1 := seconds(a, projectFPS(changes.oldRoot))
	after, ok2 := seconds(b, projectFPS(changes.root))
	return math.Abs(before-after) < 1e-9, ok1 && ok2
}

// Existing operation changes need a history entry; checked steps already describe appended operations.
func compareOps(old, next *yaml.Node, changes *[]string) {
	list := changeList{}
	compareOpsWithSummary(old, next, &list)
	*changes = append(*changes, list.details...)
}

func compareOpsWithSummary(old, next *yaml.Node, changes *changeList) {
	if old == nil || old.Kind != yaml.SequenceNode {
		return
	}
	var newer []*yaml.Node
	if next != nil && next.Kind == yaml.SequenceNode {
		newer = next.Content
	}
	previous := old.Content
	var matches [][2]int
	matchOps(previous, newer, 0, 0, &matches, changes)
	oldStart, newStart := 0, 0
	for _, match := range matches {
		compareOpRange(previous[oldStart:match[0]], newer[newStart:match[1]], oldStart, changes)
		oldStart, newStart = match[0]+1, match[1]+1
	}
	compareOpRange(previous[oldStart:], newer[newStart:], oldStart, changes)
}

// matchOps finds the longest ordered match with memory proportional to the operation lists.
func matchOps(a, b []*yaml.Node, ai, bi int, matches *[][2]int, changes *changeList) {
	if len(a) == 0 || len(b) == 0 {
		return
	}
	if len(a) == 1 {
		for j, node := range b {
			if sameTimedNode(a[0], node, "", changes) {
				*matches = append(*matches, [2]int{ai, bi + j})
				break
			}
		}
		return
	}
	mid := len(a) / 2
	left, right := opScores(a[:mid], b, false, changes), opScores(a[mid:], b, true, changes)
	split, best := 0, -1
	for j := 0; j <= len(b); j++ {
		if score := left[j] + right[len(b)-j]; score > best {
			split, best = j, score
		}
	}
	matchOps(a[:mid], b[:split], ai, bi, matches, changes)
	matchOps(a[mid:], b[split:], ai+mid, bi+split, matches, changes)
}

func opScores(a, b []*yaml.Node, reverse bool, changes *changeList) []int {
	row := make([]int, len(b)+1)
	for i := range a {
		previous := 0
		for j := range b {
			old, x, y := row[j+1], i, j
			if reverse {
				x, y = len(a)-1-i, len(b)-1-j
			}
			if sameTimedNode(a[x], b[y], "", changes) {
				row[j+1] = previous + 1
			} else {
				row[j+1] = max(row[j], old)
			}
			previous = old
		}
	}
	return row
}

func compareOpRange(old, next []*yaml.Node, offset int, changes *changeList) {
	for i, op := range old {
		path := fmt.Sprintf("operation %d", offset+i+1)
		if i >= len(next) {
			changes.add(path, op, nil)
		} else if !sameTimedNode(op, next[i], "", changes) {
			changes.add(path, op, next[i])
		}
	}
}

func sameTimedNode(a, b *yaml.Node, path string, changes *changeList) bool {
	if a.Kind != b.Kind || len(a.Content) != len(b.Content) {
		return false
	}
	if a.Kind == yaml.ScalarNode {
		if equal, ok := sameTime(a.Value, b.Value, changes); ok {
			return equal
		}
		return a.Tag == b.Tag && a.Value == b.Value
	}
	if a.Tag != b.Tag || a.Value != b.Value {
		return false
	}
	if a.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(a.Content); i += 2 {
			found := false
			for j := 0; j+1 < len(b.Content); j += 2 {
				if sameNode(a.Content[i], b.Content[j]) && sameTimedNode(a.Content[i+1], b.Content[j+1],
					childPath(path, a.Content[i].Value), changes) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	for i := range a.Content {
		if !sameTimedNode(a.Content[i], b.Content[i], path, changes) {
			return false
		}
	}
	return true
}

func sameNode(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || a.Tag != b.Tag || a.Value != b.Value || len(a.Content) != len(b.Content) {
		return false
	}
	if a.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(a.Content); i += 2 {
			found := false
			for j := 0; j+1 < len(b.Content); j += 2 {
				if sameNode(a.Content[i], b.Content[j]) && sameNode(a.Content[i+1], b.Content[j+1]) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	for i := range a.Content {
		if !sameNode(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}

func childPath(path, key string) string {
	key = strings.ReplaceAll(key, "_", " ")
	switch key {
	case "tracks":
		key = "track"
	case "clips":
		key = "clip"
	}
	if path == "" {
		return key
	}
	return path + ", " + key
}

func nodeField(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func nodeValue(n *yaml.Node, key string) string {
	if v := nodeField(n, key); v != nil && v.Kind == yaml.ScalarNode {
		return v.Value
	}
	return ""
}

func seconds(s string, fps float64) (float64, bool) {
	if fps <= 0 || fps != math.Trunc(fps) {
		return 0, false
	}
	suffix := "s"
	if strings.HasSuffix(s, "f") {
		if fps <= 0 {
			return 0, false
		}
		suffix = "f"
	} else if !strings.HasSuffix(s, "s") {
		return 0, false
	}
	n, ok := new(big.Rat).SetString(strings.TrimSuffix(s, suffix))
	if !ok || n.Sign() < 0 || (suffix == "f" && !n.IsInt()) {
		return 0, false
	}
	if suffix == "s" {
		n.Mul(n, new(big.Rat).SetInt64(int64(fps)))
	}
	n.Add(n, big.NewRat(1, 2))
	frames := new(big.Int).Quo(n.Num(), n.Denom())
	value, _ := new(big.Rat).SetFrac(frames, big.NewInt(int64(fps))).Float64()
	return value, !math.IsInf(value, 0)
}

func shortTime(n float64) string {
	n = math.Round(n*10) / 10
	minutes := int(n / 60)
	seconds := n - float64(minutes*60)
	return fmt.Sprintf("%d:%04.1f", minutes, seconds)
}

func projectFPS(root *yaml.Node) float64 {
	fps, _ := strconv.ParseFloat(nodeValue(nodeField(root, "output"), "fps"), 64)
	if math.IsNaN(fps) || math.IsInf(fps, 0) {
		return 0
	}
	return fps
}

func summarizeChange(path string, old, next, oldRoot, root *yaml.Node) string {
	fps := projectFPS(root)
	if strings.HasPrefix(path, "media, ") {
		key := strings.TrimPrefix(path, "media, ")
		switch {
		case old == nil && next != nil:
			return "Added media " + key
		case old != nil && next == nil:
			return "Removed media " + key
		default:
			return "Changed media " + key
		}
	}
	var track, clip int
	trackFields, _ := fmt.Sscanf(path, "track %d", &track)
	if old == nil && next != nil && trackFields == 1 && !strings.Contains(path, ",") {
		name := nodeValue(next, "name")
		if name == "" {
			name = strconv.Itoa(track)
		}
		if clips := nodeField(next, "clips"); clips != nil && clips.Kind == yaml.SequenceNode {
			text := 0
			for _, c := range clips.Content {
				if nodeField(c, "text") != nil {
					text++
				}
			}
			if text == len(clips.Content) && text > 0 {
				label := " text clips"
				if text == 1 {
					label = " text clip"
				}
				summary := fmt.Sprintf("Added track %s with %d%s", name, text, label)
				start, end, ok := 0.0, 0.0, true
				for i, c := range clips.Content {
					at, a := seconds(nodeValue(c, "at"), fps)
					length, b := seconds(nodeValue(c, "length"), fps)
					if !a || !b || at < 0 || length < 0 {
						ok = false
						break
					}
					if i == 0 || at < start {
						start = at
					}
					if at+length > end {
						end = at + length
					}
				}
				if ok {
					summary += " (" + shortTime(start) + "–" + shortTime(end) + ")"
				}
				return summary
			}
		}
		return "Added track " + name
	}
	clipFields, _ := fmt.Sscanf(path, "track %d, clip %d", &track, &clip)
	if clipFields == 2 {
		id := fmt.Sprintf("clip %d", clip)
		tracks := nodeField(root, "tracks")
		if tracks != nil && track > 0 && track <= len(tracks.Content) {
			clips := nodeField(tracks.Content[track-1], "clips")
			if clips != nil && clip > 0 && clip <= len(clips.Content) {
				if value := nodeValue(clips.Content[clip-1], "id"); value != "" {
					id = value
				}
			}
			if old == nil && next != nil {
				name := nodeValue(tracks.Content[track-1], "name")
				summary := "Added clip " + id
				if media := nodeValue(next, "media"); media != "" {
					summary += " from media " + media
				}
				if name != "" {
					summary += " on track " + name
				}
				return summary
			}
		}
		if next != nil && old != nil {
			switch {
			case strings.HasSuffix(path, ", text"):
				return "Changed text of " + id
			case strings.HasSuffix(path, ", at"):
				if at, ok := seconds(next.Value, fps); ok && at >= 0 {
					if !strings.HasPrefix(id, "clip") {
						id = "clip " + id
					}
					return "Moved " + id + " to " + shortTime(at)
				}
			case strings.HasSuffix(path, ", length"), strings.HasSuffix(path, ", in"), strings.HasSuffix(path, ", out"):
				before, a := seconds(old.Value, projectFPS(oldRoot))
				after, b := seconds(next.Value, fps)
				delta := before - after
				if strings.HasSuffix(path, ", in") {
					delta = after - before
				}
				if a && b && delta > 0 && after >= 0 {
					part := "length"
					if strings.HasSuffix(path, ", in") {
						part = "start"
					}
					if strings.HasSuffix(path, ", out") {
						part = "end"
					}
					return fmt.Sprintf("Trimmed %s %s to %s (−%.1f s)", id, part, shortTime(after), delta)
				}
			}
		}
	}
	if path == "" {
		path = "project"
	}
	return "Changed " + path
}

func describeChange(path string, old, next *yaml.Node) string {
	if path == "" {
		path = "project"
	}
	if next == nil {
		var fields []string
		if old != nil {
			scalarFields(old, "", &fields)
		}
		if len(fields) > 0 {
			return path + ": removed " + strings.Join(fields, ", ")
		}
		return path + ": removed"
	}
	if next.Kind == yaml.ScalarNode {
		if old == nil {
			return path + ": added " + next.Value
		}
		return path + ": changed to " + next.Value
	}
	if next.Kind == yaml.MappingNode {
		var fields []string
		scalarFields(next, "", &fields)
		if len(fields) > 0 {
			verb := "changed to "
			if old == nil {
				verb = "added "
			}
			return path + ": " + verb + strings.Join(fields, ", ")
		}
	}
	if old == nil {
		return path + ": added"
	}
	return path + ": changed"
}

func scalarFields(node *yaml.Node, prefix string, fields *[]string) {
	switch node.Kind {
	case yaml.ScalarNode:
		*fields = append(*fields, strings.TrimSpace(prefix+" "+node.Value))
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			scalarFields(node.Content[i+1], strings.TrimSpace(prefix+" "+node.Content[i].Value), fields)
		}
	case yaml.SequenceNode:
		for _, child := range node.Content {
			scalarFields(child, prefix, fields)
		}
	}
}
