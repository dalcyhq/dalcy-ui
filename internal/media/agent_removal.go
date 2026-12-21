package media

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"go.yaml.in/yaml/v3"
)

// removalOnlyDiagnostic returns why cand is not base with some ops removed, or "" when it is. Every project field
// other than ops must be unchanged, and the ops left must be base's ops in their order, each unchanged.
func removalOnlyDiagnostic(base, cand []byte) string {
	const prefix = "after object detection only removing existing ops is allowed without review; "
	b, err := decodeProject(base)
	if err != nil {
		return prefix + "the live project could not be read"
	}
	if reason := plainYAML(cand); reason != "" {
		return prefix + reason
	}
	c, err := decodeProject(cand)
	if err != nil {
		return prefix + "the edited project is not valid YAML: " + err.Error()
	}
	baseOps, baseErr := opsOf(b)
	candOps, candErr := opsOf(c)
	if baseErr != nil || candErr != nil {
		return prefix + "ops must be a list"
	}
	delete(b, "ops")
	delete(c, "ops")
	if canon(b) != canon(c) {
		return prefix + "a field other than ops changed; use propose_plan for that change"
	}
	// Match from the end, so that among identical ops the earliest ones count as removed. A removed cut then sits as
	// early as it can, and an ambiguous removal is judged by the stricter reading.
	kept := make([]bool, len(baseOps))
	next := len(baseOps) - 1
	for i := len(candOps) - 1; i >= 0; i-- {
		for next >= 0 && canon(baseOps[next]) != canon(candOps[i]) {
			next--
		}
		if next < 0 {
			return prefix + "an op was added or changed or moved; use propose_plan for that change"
		}
		kept[next] = true
		next--
	}
	if len(candOps) >= len(baseOps) {
		return prefix + "no op was removed"
	}
	// Ops run in list order, each on the timeline the ops before it left. Removing a cut moves the footage a later
	// layer covers, and a layer can be a privacy mosaic, so that removal needs the user's review.
	shifted := false
	for i := len(baseOps) - 1; i >= 0; i-- {
		switch {
		case kept[i] && opName(baseOps[i]) == "layer.add":
			shifted = true
		case !kept[i] && shifted && opName(baseOps[i]) == "range.cut":
			return prefix + "removing a range.cut would move the footage a later layer.add covers; use propose_plan " +
				"for that change"
		}
	}
	return ""
}

func opName(op any) string {
	m, _ := op.(map[string]any)
	name, _ := m["op"].(string)
	return name
}

func decodeProject(data []byte) (map[string]any, error) {
	var doc map[string]any
	if err := yaml.NewDecoder(bytes.NewReader(data)).Decode(&doc); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("the project is empty")
	}
	return doc, nil
}

func opsOf(doc map[string]any) ([]any, error) {
	switch ops := doc["ops"].(type) {
	case nil:
		return nil, nil
	case []any:
		return ops, nil
	default:
		return nil, fmt.Errorf("ops is not a list")
	}
}

// canon is a value's YAML text, with map keys sorted, so two values compare by content.
func canon(v any) string {
	out, err := yaml.Marshal(v)
	if err != nil {
		return fmt.Sprintf("unencodable %T", v)
	}
	return string(out)
}

// plainYAML returns why data is not one plain YAML document: a second document, an anchor, alias, explicit tag, merge
// key or non-string key could make dalcy read the file differently from the decoded values compared above.
func plainYAML(data []byte) string {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		return "the edited project is not valid YAML: " + err.Error()
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return "the edited project must be one YAML document"
	}
	var walk func(n *yaml.Node) bool
	walk = func(n *yaml.Node) bool {
		if n.Anchor != "" || n.Kind == yaml.AliasNode || n.Style&yaml.TaggedStyle != 0 {
			return false
		}
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if k := n.Content[i]; k.Kind != yaml.ScalarNode || k.Tag != "!!str" || k.Value == "<<" {
					return false
				}
			}
		}
		for _, child := range n.Content {
			if !walk(child) {
				return false
			}
		}
		return true
	}
	if !walk(&root) {
		return "the edited project uses an anchor, alias, tag, merge key or non-string key"
	}
	return ""
}
