package media

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
)

const appliedFile = ".dalcy/ui/applied-edits.json"

type appliedHistory struct {
	Base       string   `json:"base"`
	Revision   string   `json:"revision"`
	Committed  bool     `json:"committed"`
	Earlier    []string `json:"earlier"`
	Added      []string `json:"added"`
	EarlierOps []int    `json:"earlier_ops"`
	AddedOps   []int    `json:"added_ops"`
}

// appliedAt accepts either side of an interrupted project replacement.
func appliedAt(root *os.Root, revision string) ([]string, []int) {
	b, err := root.ReadFile(appliedFile)
	var h appliedHistory
	if err != nil || json.Unmarshal(b, &h) != nil {
		return nil, nil
	}
	if revision == h.Revision || h.Committed {
		return append(h.Earlier, h.Added...), append(h.EarlierOps, h.AddedOps...)
	}
	if revision == h.Base {
		return h.Earlier, h.EarlierOps
	}
	return nil, nil
}

func saveApplied(root *os.Root, before, after []byte) error {
	base, revision := projectRevision(before), projectRevision(after)
	earlier, earlierOps := appliedAt(root, base)
	added := projectChanges(before, after)
	var doc struct {
		Ops []yaml.Node `yaml:"ops"`
	}
	_ = yaml.Unmarshal(after, &doc)
	addedOps := make([]int, len(added))
	for i := range addedOps {
		addedOps[i] = len(doc.Ops)
	}
	h := appliedHistory{Base: base, Revision: revision, Earlier: earlier, EarlierOps: earlierOps, Added: added, AddedOps: addedOps}
	return writeApplied(root, h)
}

func commitApplied(root *os.Root, revision string) error {
	b, err := root.ReadFile(appliedFile)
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

func projectChanges(before, after []byte) []string {
	var old, next yaml.Node
	if yaml.Unmarshal(before, &old) != nil || yaml.Unmarshal(after, &next) != nil || len(old.Content) == 0 || len(next.Content) == 0 {
		return []string{"Project settings changed"}
	}
	var changes []string
	compareNodes(old.Content[0], next.Content[0], "", &changes)
	return changes
}

func compareNodes(old, next *yaml.Node, path string, changes *[]string) {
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
					*changes = append(*changes, describeChange(name, nil, effect))
				} else {
					*changes = append(*changes, describeChange(name, effect, nil))
				}
			}
			return
		}
	}
	if old == nil || next == nil || old.Kind != next.Kind {
		*changes = append(*changes, describeChange(path, old, next))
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
				compareOps(old.Content[i+1], keys[key], changes)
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
		if old.Tag != next.Tag || old.Value != next.Value {
			*changes = append(*changes, describeChange(path, old, next))
		}
	}
}

// Existing operation changes need a history entry; checked steps already describe appended operations.
func compareOps(old, next *yaml.Node, changes *[]string) {
	if old == nil || old.Kind != yaml.SequenceNode {
		return
	}
	var newer []*yaml.Node
	if next != nil && next.Kind == yaml.SequenceNode {
		newer = next.Content
	}
	previous := old.Content
	// A bounded table avoids quadratic memory for unusually large operation lists.
	if len(previous) > 0 && len(newer) > 1000000/len(previous) {
		compareOpRange(previous, newer, 0, changes)
		return
	}
	dp := make([][]int, len(previous)+1)
	for i := range dp {
		dp[i] = make([]int, len(newer)+1)
	}
	for i := len(previous) - 1; i >= 0; i-- {
		for j := len(newer) - 1; j >= 0; j-- {
			if sameNode(previous[i], newer[j]) {
				dp[i][j] = 1 + dp[i+1][j+1]
			} else {
				dp[i][j] = max(dp[i+1][j], dp[i][j+1])
			}
		}
	}
	oldStart, newStart, i, j := 0, 0, 0, 0
	for i < len(previous) && j < len(newer) {
		if sameNode(previous[i], newer[j]) {
			compareOpRange(previous[oldStart:i], newer[newStart:j], oldStart, changes)
			i++
			j++
			oldStart, newStart = i, j
		} else if dp[i+1][j] >= dp[i][j+1] {
			i++
		} else {
			j++
		}
	}
	compareOpRange(previous[oldStart:], newer[newStart:], oldStart, changes)
}

func compareOpRange(old, next []*yaml.Node, offset int, changes *[]string) {
	for i, op := range old {
		path := fmt.Sprintf("operation %d", offset+i+1)
		if i >= len(next) {
			*changes = append(*changes, describeChange(path, op, nil))
		} else if !sameNode(op, next[i]) {
			*changes = append(*changes, describeChange(path, op, next[i]))
		}
	}
}

func sameNode(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || a.Tag != b.Tag || a.Value != b.Value || len(a.Content) != len(b.Content) {
		return false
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
