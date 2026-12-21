package change

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// step is one element of a path into a YAML document: a mapping key, or a
// sequence index when key is "".
type step struct {
	key string
	idx int
}

func (s step) String() string {
	if s.key == "" {
		return "[" + strconv.Itoa(s.idx) + "]"
	}
	return "." + s.key
}

func pathString(p []step) string {
	var b strings.Builder
	for _, s := range p {
		b.WriteString(s.String())
	}
	if b.Len() == 0 {
		return "."
	}
	return b.String()
}

// edit sets the value at path to node, or removes the key when node is nil.
type edit struct {
	path []step
	node *yaml.Node
}

// MergeDocument applies the difference between the YAML documents before
// and after to eff and returns eff re-encoded. Every value the difference
// touches must be in eff what it is in before (else an error naming the
// path): git then holds what the template rendered there, and the change
// replaces exactly that.
func MergeDocument(eff, before, after string) (string, error) {
	e, err := parse(eff)
	if err != nil {
		return "", fmt.Errorf("in git: %w", err)
	}
	b, err := parse(before)
	if err != nil {
		return "", err
	}
	a, err := parse(after)
	if err != nil {
		return "", err
	}
	var edits []edit
	diff(b, a, nil, &edits)
	if len(edits) == 0 {
		return eff, nil
	}
	for _, ed := range edits {
		want, wok := lookup(b, ed.path)
		have, hok := lookup(e, ed.path)
		if wok != hok || (wok && !equal(want, have)) {
			return "", fmt.Errorf("%s is not what the template renders (changed in git, or the template changed since the order); re-order or change the file in git", pathString(ed.path))
		}
	}
	// Only values on their own line change (a resize): edit those lines and
	// leave the rest of the file as git has it, indentation included (#122).
	if out, ok := inPlace(eff, e, edits); ok {
		return out, nil
	}
	for _, ed := range edits {
		if err := apply(e, ed); err != nil {
			return "", fmt.Errorf("%s: %w", pathString(ed.path), err)
		}
	}
	return encode(e)
}

// encode writes a document node the way MergeDocument does.
func encode(e *yaml.Node) (string, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{e}}); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func parse(doc string) (*yaml.Node, error) {
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(doc), &n); err != nil {
		return nil, err
	}
	if n.Kind != yaml.DocumentNode || len(n.Content) != 1 {
		return nil, errors.New("not a single YAML document")
	}
	return n.Content[0], nil
}

func value(n *yaml.Node) any {
	var v any
	if err := n.Decode(&v); err != nil {
		return n.Value
	}
	return v
}

func equal(a, b *yaml.Node) bool { return reflect.DeepEqual(value(a), value(b)) }

func mapGet(m *yaml.Node, key string) (*yaml.Node, int) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1], i
		}
	}
	return nil, -1
}

// diff collects the edits that turn before into after.
func diff(before, after *yaml.Node, path []step, out *[]edit) {
	at := func(s step) []step { return append(append([]step{}, path...), s) }
	switch {
	case before.Kind == yaml.MappingNode && after.Kind == yaml.MappingNode:
		for i := 0; i+1 < len(before.Content); i += 2 {
			k := before.Content[i].Value
			if av, _ := mapGet(after, k); av != nil {
				diff(before.Content[i+1], av, at(step{key: k}), out)
			} else {
				*out = append(*out, edit{path: at(step{key: k})})
			}
		}
		for i := 0; i+1 < len(after.Content); i += 2 {
			k := after.Content[i].Value
			if bv, _ := mapGet(before, k); bv == nil {
				*out = append(*out, edit{path: at(step{key: k}), node: after.Content[i+1]})
			}
		}
	case before.Kind == yaml.SequenceNode && after.Kind == yaml.SequenceNode && len(before.Content) == len(after.Content):
		for i := range before.Content {
			diff(before.Content[i], after.Content[i], at(step{idx: i}), out)
		}
	default:
		if !equal(before, after) {
			*out = append(*out, edit{path: path, node: after})
		}
	}
}

func lookup(n *yaml.Node, path []step) (*yaml.Node, bool) {
	for _, s := range path {
		switch {
		case s.key != "" && n.Kind == yaml.MappingNode:
			v, _ := mapGet(n, s.key)
			if v == nil {
				return nil, false
			}
			n = v
		case s.key == "" && n.Kind == yaml.SequenceNode && s.idx < len(n.Content):
			n = n.Content[s.idx]
		default:
			return nil, false
		}
	}
	return n, true
}

// keepComments copies the comments of the value it replaces onto n.
func keepComments(old, n *yaml.Node) *yaml.Node {
	c := *n
	if c.HeadComment == "" {
		c.HeadComment = old.HeadComment
	}
	if c.LineComment == "" {
		c.LineComment = old.LineComment
	}
	if c.FootComment == "" {
		c.FootComment = old.FootComment
	}
	return &c
}

func apply(root *yaml.Node, ed edit) error {
	if len(ed.path) == 0 {
		if ed.node == nil {
			return errors.New("cannot remove the document")
		}
		*root = *ed.node
		return nil
	}
	parent, ok := lookup(root, ed.path[:len(ed.path)-1])
	if !ok {
		return errors.New("its parent is missing in git")
	}
	last := ed.path[len(ed.path)-1]
	if last.key == "" {
		if parent.Kind != yaml.SequenceNode || last.idx >= len(parent.Content) || ed.node == nil {
			return errors.New("not a list item in git")
		}
		parent.Content[last.idx] = keepComments(parent.Content[last.idx], ed.node)
		return nil
	}
	if parent.Kind != yaml.MappingNode {
		return errors.New("its parent is not a mapping in git")
	}
	_, i := mapGet(parent, last.key)
	switch {
	case ed.node == nil && i >= 0:
		parent.Content = append(parent.Content[:i], parent.Content[i+2:]...)
	case ed.node != nil && i >= 0:
		parent.Content[i+1] = keepComments(parent.Content[i+1], ed.node)
	case ed.node != nil:
		parent.Content = append(parent.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: last.key}, ed.node)
	}
	return nil
}

// inPlace replaces the scalar values the edits change in the text of eff,
// line by line, when every edit replaces a single-line block scalar with
// another one and no two edits share a line. Otherwise ok is false and the
// caller re-encodes the document.
func inPlace(eff string, root *yaml.Node, edits []edit) (string, bool) {
	lines := strings.Split(eff, "\n")
	seen := map[int]bool{}
	type change struct {
		line, col int
		old       string
		text      string
	}
	var changes []change
	for _, ed := range edits {
		have, ok := lookup(root, ed.path)
		if !ok || ed.node == nil || ed.node.Kind != yaml.ScalarNode || have.Kind != yaml.ScalarNode ||
			have.Line < 1 || have.Line > len(lines) || seen[have.Line] ||
			have.Style&(yaml.LiteralStyle|yaml.FoldedStyle|yaml.FlowStyle) != 0 || strings.Contains(have.Value, "\n") {
			return "", false
		}
		seen[have.Line] = true
		n := *ed.node
		n.HeadComment, n.LineComment, n.FootComment = "", "", ""
		raw, err := yaml.Marshal(&n)
		if err != nil {
			return "", false
		}
		text := strings.TrimSuffix(string(raw), "\n")
		if strings.Contains(text, "\n") {
			return "", false
		}
		line := lines[have.Line-1]
		col := have.Column - 1
		if col < 0 || col > len(line) {
			return "", false
		}
		old := line[col:]
		if i := strings.Index(old, " #"); i >= 0 {
			old = old[:i]
		}
		old = strings.TrimRight(old, " \t")
		// the old token must parse as the value git holds
		var v1 any
		if yaml.Unmarshal([]byte(old), &v1) != nil || !reflect.DeepEqual(v1, value(have)) {
			return "", false
		}
		changes = append(changes, change{line: have.Line - 1, col: col, old: old, text: text})
	}
	for _, c := range changes {
		l := lines[c.line]
		lines[c.line] = l[:c.col] + c.text + l[c.col+len(c.old):]
	}
	return strings.Join(lines, "\n"), true
}
