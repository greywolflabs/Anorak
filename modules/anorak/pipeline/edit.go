// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// EditError is an edit refused because it can't be made without changing more of the file than asked.
type EditError struct {
	Field  string
	Reason string
}

func (e *EditError) Error() string {
	return e.Field + " " + e.Reason + "; edit this part in YAML"
}

// editor splices one change into a file's bytes, and checks the result reads as the file with that change only.
type editor struct {
	t       *text
	m       *measurer
	root    *yaml.Node
	jobs    *yaml.Node
	graph   *Graph
	want    map[string]any
	splices []splice
	field   string
	unit    int // the file's indentation step
	seq     int // how far a block sequence's dashes sit right of its key
}

type splice struct {
	start, end int
	text       string
}

func open(content []byte, field string) (*editor, error) {
	e, err := openDoc(content, field, "a pipeline file must be a block mapping")
	if err != nil {
		return nil, err
	}
	e.graph, _ = ParseGraph("", content)
	if e.graph == nil {
		return nil, errors.New("not a pipeline file")
	}
	if e.jobs = mapGet(e.root, "jobs"); e.jobs == nil {
		return nil, errors.New("a pipeline file needs a jobs key")
	}
	return e, nil
}

// openDoc reads any YAML file whose top is a block mapping for editing; notMapping is the error when it isn't.
func openDoc(content []byte, field, notMapping string) (*editor, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(content, &doc); err != nil {
		return nil, fmt.Errorf("invalid yaml: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode || doc.Content[0].Style&yaml.FlowStyle != 0 {
		return nil, errors.New(notMapping)
	}
	budget := maxNodes
	if err := checkAliases(&doc, map[*yaml.Node]bool{}, &budget); err != nil {
		return nil, err
	}
	t := newText(content)
	m, err := measure(t, &doc)
	if err != nil {
		return nil, &EditError{Field: "the file", Reason: "has a layout the editor can't place edits in (" + err.Error() + ")"}
	}
	e := &editor{t: t, m: m, root: doc.Content[0], field: field, unit: 2}
	if err := yaml.Unmarshal(content, &e.want); err != nil {
		return nil, err
	}
	e.detectIndent()
	return e, nil
}

// detectIndent reads the indentation step and the sequence style from the first nested block mapping and sequence.
func (e *editor) detectIndent() {
	unit, seq := 0, -1
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind != yaml.MappingNode || n.Style&yaml.FlowStyle != 0 {
			for _, c := range n.Content {
				walk(c)
			}
			return
		}
		in := e.m.blockIndent(n)
		for i := 1; i < len(n.Content); i += 2 {
			v := n.Content[i]
			if v.Style&yaml.FlowStyle == 0 && len(v.Content) > 0 && (v.Kind == yaml.MappingNode || v.Kind == yaml.SequenceNode) {
				d := e.m.blockIndent(v) - in
				if v.Kind == yaml.MappingNode && unit == 0 && d > 0 {
					unit = d
				}
				if v.Kind == yaml.SequenceNode && seq < 0 && d >= 0 {
					seq = d
				}
			}
			walk(v)
		}
	}
	walk(e.root)
	if unit > 0 {
		e.unit = unit
	}
	e.seq = e.unit
	if seq >= 0 {
		e.seq = seq
	}
}

func (e *editor) refuse(reason string) error {
	return &EditError{Field: e.field, Reason: reason}
}

func (e *editor) splice(start, end int, text string) {
	e.splices = append(e.splices, splice{start, end, text})
}

// finish applies the splices and returns the new file, if it reads exactly as the intended change says.
func (e *editor) finish() ([]byte, error) {
	slices.SortStableFunc(e.splices, func(a, b splice) int {
		if a.start != b.start {
			return b.start - a.start
		}
		return b.end - a.end // a removal before an insertion at its start, so the insertion survives
	})
	out := slices.Clone(e.t.src)
	limit := len(out)
	for _, s := range e.splices {
		if s.end > limit {
			return nil, e.refuse("couldn't be changed without overlapping edits")
		}
		out = slices.Concat(out[:s.start], []byte(s.text), out[s.end:])
		limit = s.start
	}
	var got map[string]any
	if err := yaml.Unmarshal(out, &got); err != nil || !reflect.DeepEqual(got, e.want) && (len(got) > 0 || len(e.want) > 0) { // an emptied file reads as nil
		return nil, e.refuse("couldn't be changed without touching the rest of the file")
	}
	return out, nil
}

// job returns a node's key and value nodes, and its graph node.
func (e *editor) job(id string) (*yaml.Node, *yaml.Node, *Node, error) {
	i := keyIndex(e.jobs, id)
	if i < 0 {
		return nil, nil, nil, fmt.Errorf("no node %q", id)
	}
	k, v := e.jobs.Content[i], e.jobs.Content[i+1]
	if err := e.shared(v); err != nil {
		return nil, nil, nil, err
	}
	if v.Kind != yaml.MappingNode {
		return nil, nil, nil, fmt.Errorf("node %q isn't a mapping", id)
	}
	n := &e.graph.Nodes[slices.IndexFunc(e.graph.Nodes, func(n Node) bool { return n.ID == id })]
	return k, v, n, nil
}

func (e *editor) wantJobs() map[string]any {
	jobs, _ := e.want["jobs"].(map[string]any)
	return jobs
}

func (e *editor) wantJob(id string) map[string]any {
	job, _ := e.wantJobs()[id].(map[string]any)
	return job
}

// wantStep is the decoded form of a job's first step, the step of agent, prompt, approval, tool and custom nodes.
func wantStep(job map[string]any) map[string]any {
	steps, _ := job["steps"].([]any)
	if len(steps) == 0 {
		return nil
	}
	step, _ := steps[0].(map[string]any)
	return step
}

// shared refuses a change inside n when n, or what holds it up to the jobs: mapping, is reused through an anchor or
// written through an alias, since the change would reach the other places too.
func (e *editor) shared(n *yaml.Node) error {
	for x := n; x != nil && x != e.jobs && x != e.root; x = e.m.parent[x] {
		switch {
		case x.Kind == yaml.AliasNode:
			return e.refuse("comes from an alias (*" + x.Value + ")")
		case x.Anchor != "":
			return e.refuse("is anchored (&" + x.Anchor + "), so its aliases would change too")
		}
	}
	return nil
}

// holdsAnchor reports whether n or anything in it carries an anchor.
func holdsAnchor(n *yaml.Node) bool {
	return n.Anchor != "" || slices.ContainsFunc(n.Content, holdsAnchor)
}

// block refuses adding or removing entries of a flow collection.
func (e *editor) block(n *yaml.Node) error {
	if n.Style&yaml.FlowStyle != 0 {
		return e.refuse("is written in flow style ({…} or […])")
	}
	return nil
}

func keyIndex(m *yaml.Node, key string) int {
	if m == nil || m.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

// lines is the whole lines an entry of a block collection is written on: from its first line, with the comment lines
// right above it at its indentation, to its last line, with the comment lines right below it indented deeper.
func (e *editor) lines(first, last *yaml.Node) (int, int, error) {
	t := e.t
	start := e.m.ext[first].start
	if p := e.m.parent[first]; p != nil && p.Kind == yaml.SequenceNode {
		start = e.m.dash(start)
	}
	if start < 0 || !t.onlySpaceBefore(start) {
		return 0, 0, e.refuse("shares its line with other YAML")
	}
	col := start - t.lineStart(start)
	start = t.lineStart(start)
	for start > 0 {
		prev := t.lineStart(start - 1)
		if !t.comment(prev) || t.indentAt(prev) != col {
			break
		}
		start = prev
	}
	return start, e.linesEnd(last, col), nil
}

// linesEnd is where the lines of an entry indented col end: after its last line and the comment lines right below it
// indented deeper.
func (e *editor) linesEnd(last *yaml.Node, col int) int {
	t := e.t
	end := t.nextLine(e.m.ext[last].end)
	for end < len(t.src) && t.comment(end) && t.indentAt(end) > col {
		end = t.nextLine(end)
	}
	return end
}

// comment reports whether the line starting at off holds only a comment.
func (t *text) comment(off int) bool {
	return strings.HasPrefix(strings.TrimSpace(string(t.src[off:t.lineEnd(off)])), "#")
}

// remove drops the lines [start, end), and a blank line it leaves doubled.
func (e *editor) remove(start, end int) {
	t := e.t
	if start > 0 && t.blank(t.lineStart(start-1)) {
		if end == len(t.src) {
			for start > 0 && t.blank(t.lineStart(start-1)) {
				start = t.lineStart(start - 1)
			}
		} else {
			for end < len(t.src) && t.blank(end) {
				end = t.nextLine(end)
			}
		}
	}
	if end == len(t.src) && end > 0 && t.src[end-1] != '\n' && start > 0 {
		start-- // the last line had no newline, so the one before loses its own
		if start > 0 && t.src[start-1] == '\r' {
			start--
		}
	}
	e.splice(start, end, "")
}

// insert adds whole lines at a line start.
func (e *editor) insert(at int, lines string) {
	if at == len(e.t.src) && at > 0 && e.t.src[at-1] != '\n' {
		lines = e.t.nl + strings.TrimSuffix(lines, e.t.nl)
	}
	e.splice(at, at, lines)
}

// entryEnd is where the lines of a mapping's entry i end.
func (e *editor) entryEnd(m *yaml.Node, i int) int {
	k := e.m.ext[m.Content[i]].start
	return e.linesEnd(m.Content[i+1], k-e.t.lineStart(k))
}

// insertEntry writes key: value into a block mapping, before its entry at (a key index), or last when at is -1. An
// entry that shares the line of a sequence's dash can't have lines put before it, so the new one goes after it.
func (e *editor) insertEntry(m *yaml.Node, at int, key string, value any) error {
	if err := e.block(m); err != nil {
		return err
	}
	var b strings.Builder
	if err := e.render(&b, []kv{{key, value}}, e.m.blockIndent(m), ""); err != nil {
		return err
	}
	if at >= 0 && at < len(m.Content) {
		if start, _, err := e.lines(m.Content[at], m.Content[at+1]); err == nil {
			e.insert(start, b.String())
			return nil
		}
		e.insert(e.entryEnd(m, at), b.String())
		return nil
	}
	e.insert(e.entryEnd(m, len(m.Content)-2), b.String())
	return nil
}

// removeEntry drops a mapping's entry i.
func (e *editor) removeEntry(m *yaml.Node, i int) error {
	if err := e.block(m); err != nil {
		return err
	}
	start, end, err := e.lines(m.Content[i], m.Content[i+1])
	if err != nil {
		return err
	}
	e.remove(start, end)
	return nil
}

// kv is one entry to write: its value is nil (empty), a string, a flowList, a rawScalar, a []kv mapping or a []([]kv) sequence of
// mappings.
type kv struct {
	key   string
	value any
}

type flowList []string

// render writes block YAML for entries at an indentation; the first line starts with first instead when it's set.
func (e *editor) render(b *strings.Builder, entries []kv, indent int, first string) error {
	for i, en := range entries {
		if i == 0 && first != "" {
			b.WriteString(first)
		} else {
			b.WriteString(strings.Repeat(" ", indent))
		}
		b.WriteString(keyText(en.key) + ":")
		switch v := en.value.(type) {
		case nil: // an empty value, as `push:`
			b.WriteString(e.t.nl)
		case string:
			text, err := e.valueText(v, indent, false)
			if err != nil {
				return err
			}
			b.WriteString(text + e.t.nl)
		case flowList:
			b.WriteString(" " + flowText(v) + e.t.nl)
		case rawScalar:
			b.WriteString(" " + v.text + e.t.nl)
		case []kv:
			b.WriteString(e.t.nl)
			if err := e.render(b, v, indent+e.unit, ""); err != nil {
				return err
			}
		case [][]kv:
			b.WriteString(e.t.nl)
			for _, item := range v {
				dash := indent + e.seq
				if err := e.render(b, item, dash+2, strings.Repeat(" ", dash)+"- "); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// want turns entries into what YAML decodes them to.
func wantOf(value any) any {
	switch v := value.(type) {
	case string:
		_, decoded := scalarValue(v)
		return decoded
	case flowList:
		list := make([]any, len(v))
		for i, s := range v {
			list[i] = s
		}
		return list
	case rawScalar:
		return v.decoded
	case []kv:
		m := map[string]any{}
		for _, en := range v {
			m[en.key] = wantOf(en.value)
		}
		return m
	case [][]kv:
		list := make([]any, len(v))
		for i, item := range v {
			list[i] = wantOf(item)
		}
		return list
	}
	return nil
}

// valueText writes a value after its key's colon: " scalar" on the key's line, or a block scalar whose lines go one step
// right of indent, the indentation of the key's mapping.
func (e *editor) valueText(s string, indent int, flow bool) (string, error) {
	if !strings.Contains(s, "\n") {
		text, _ := scalarValue(s)
		if flow && strings.ContainsAny(text, ",[]{}") && !strings.HasPrefix(text, "'") && !strings.HasPrefix(text, `"`) {
			text = singleQuoted(s)
		}
		return " " + text, nil
	}
	if flow {
		return "", e.refuse("is written in flow style, where a value can't span lines")
	}
	return " " + e.blockText(s, indent, ""), nil
}

// keyText writes a mapping key as YAML: plain when it reads back as itself, else quoted.
func keyText(key string) string {
	var m map[string]any
	if yaml.Unmarshal([]byte(key+": 1"), &m) == nil && len(m) == 1 && m[key] == 1 {
		return key
	}
	text, _ := scalarValue(key)
	if text == key {
		return singleQuoted(key)
	}
	return text
}

// scalarValue writes a one-line string as YAML: plain when it reads back as itself, or as the number or boolean it
// spells (a timeout of 10 stays 10), else quoted. decoded is what the text reads back as.
func scalarValue(s string) (string, any) {
	if strings.ContainsAny(s, "\r\n") || strings.IndexFunc(s, func(r rune) bool { return r < ' ' && r != '\t' }) >= 0 {
		return strconv.Quote(s), s
	}
	var m map[string]any
	if s != "" && strings.TrimSpace(s) == s && yaml.Unmarshal([]byte("k: "+s), &m) == nil && len(m) == 1 {
		switch v := m["k"].(type) {
		case string:
			if v == s {
				return s, s
			}
		case int:
			if strconv.Itoa(v) == s {
				return s, v
			}
		case bool:
			if strconv.FormatBool(v) == s {
				return s, v
			}
		}
	}
	return singleQuoted(s), s
}

func singleQuoted(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func flowText(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		text, _ := scalarValue(s)
		if strings.ContainsAny(text, ",[]{}") && !strings.HasPrefix(text, "'") {
			text = singleQuoted(s)
		}
		parts[i] = text
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// blockText writes a multi-line string as a | block scalar whose lines sit one step right of indent; comment, when set,
// follows the header.
func (e *editor) blockText(s string, indent int, comment string) string {
	body := strings.TrimRight(s, "\n")
	header := "|"
	switch trailing := len(s) - len(body); {
	case trailing == 0:
		header += "-"
	case trailing > 1:
		header += "+"
	}
	lines := strings.Split(body, "\n")
	if i := slices.IndexFunc(lines, func(l string) bool { return l != "" }); i >= 0 && strings.HasPrefix(lines[i], " ") {
		header = "|" + strconv.Itoa(e.unit) + header[1:]
	}
	if comment != "" {
		header += " " + comment
	}
	pad := strings.Repeat(" ", indent+e.unit)
	var b strings.Builder
	b.WriteString(header)
	for _, l := range lines {
		b.WriteString(e.t.nl)
		if l != "" {
			b.WriteString(pad + l)
		}
	}
	for range len(s) - len(body) - 1 {
		b.WriteString(e.t.nl)
	}
	return b.String()
}

// replaceScalar writes value in place of the scalar v, the value of a key in mapping m.
func (e *editor) replaceScalar(m, v *yaml.Node, value string) error {
	if err := e.shared(v); err != nil {
		return err
	}
	if v.Kind != yaml.ScalarNode {
		return e.refuse("is a list or a mapping")
	}
	if v.Style&yaml.TaggedStyle != 0 {
		return e.refuse("has a YAML tag (" + v.Tag + ")")
	}
	t := e.t
	x := e.m.ext[v]
	flow := m.Style&yaml.FlowStyle != 0
	isBlock := v.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0
	if header, _, _ := strings.Cut(string(t.src[x.start:t.lineEnd(x.start)]), " #"); isBlock && strings.Contains(header, "+") {
		return e.refuse("keeps its trailing blank lines (|+)")
	}
	end, comment := x.end, ""
	if isBlock {
		header := string(t.src[x.start:t.lineEnd(x.start)])
		if i := strings.Index(header, " #"); i >= 0 {
			comment = strings.TrimSpace(header[i:])
		}
	} else if rest := strings.TrimSpace(string(t.src[x.end:t.lineEnd(x.end)])); strings.HasPrefix(rest, "#") && strings.Contains(value, "\n") {
		end, comment = t.lineEnd(x.end), rest
	}
	indent := e.m.blockIndent(m)
	var text string
	switch {
	case strings.Contains(value, "\n") && flow:
		return e.refuse("is written in flow style, where a value can't span lines")
	case strings.Contains(value, "\n"):
		text = e.blockText(value, indent, comment)
	default:
		s, err := e.valueText(value, indent, flow)
		if err != nil {
			return err
		}
		text = s[1:]
		if comment != "" {
			text += " " + comment
		}
	}
	if x.start == x.end {
		text = " " + text
	}
	e.splice(x.start, end, text)
	return nil
}

// setKey sets key to value in mapping m, whose decoded form is want.
func (e *editor) setKey(m *yaml.Node, want map[string]any, key, value string, at int) error {
	if err := e.shared(m); err != nil {
		return err
	}
	if i := keyIndex(m, key); i >= 0 {
		if err := e.replaceScalar(m, m.Content[i+1], value); err != nil {
			return err
		}
	} else if err := e.insertEntry(m, at, key, value); err != nil {
		return err
	}
	_, want[key] = scalarValue(value)
	if strings.Contains(value, "\n") {
		want[key] = value
	}
	return nil
}

// removeKey drops key from mapping m, whose decoded form is want.
func (e *editor) removeKey(m *yaml.Node, want map[string]any, key string) error {
	if keyIndex(m, "<<") >= 0 {
		return e.refuse("merges keys from an alias (<<), which could bring the key back")
	}
	i := keyIndex(m, key)
	if i < 0 {
		return nil
	}
	if err := e.shared(m.Content[i+1]); err != nil {
		return err
	}
	if err := e.removeEntry(m, i); err != nil {
		return err
	}
	delete(want, key)
	return nil
}

// after returns the key index just past the last of keys present in m, for a new entry to follow them.
func after(m *yaml.Node, keys ...string) int {
	at := 0
	for _, k := range keys {
		if i := keyIndex(m, k); i >= 0 {
			at = max(at, i+2)
		}
	}
	return at
}
