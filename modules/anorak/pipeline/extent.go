// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"
)

// text is a file's bytes with its line starts, to turn yaml's 1-based line and character column into byte offsets.
type text struct {
	src   []byte
	lines []int
	nl    string
}

func newText(src []byte) *text {
	t := &text{src: src, lines: []int{0}, nl: "\n"}
	for i, c := range src {
		if c == '\n' {
			t.lines = append(t.lines, i+1)
		}
	}
	if crlf := bytes.Count(src, []byte("\r\n")); crlf > 0 && crlf == len(t.lines)-1 {
		t.nl = "\r\n"
	}
	return t
}

func (t *text) offset(line, col int) int {
	if line < 1 || line > len(t.lines) {
		return len(t.src)
	}
	i := t.lines[line-1]
	for c := 1; c < col && i < len(t.src) && t.src[i] != '\n'; c++ {
		_, size := utf8.DecodeRune(t.src[i:])
		i += size
	}
	return i
}

func (t *text) lineStart(off int) int {
	return bytes.LastIndexByte(t.src[:off], '\n') + 1
}

// lineEnd is the offset of the newline ending off's line (before a \r), or the file's end.
func (t *text) lineEnd(off int) int {
	end := len(t.src)
	if i := bytes.IndexByte(t.src[off:], '\n'); i >= 0 {
		end = off + i
	}
	if end > off && t.src[end-1] == '\r' {
		end--
	}
	return end
}

// nextLine is the start of the line after off's, or the file's end.
func (t *text) nextLine(off int) int {
	if i := bytes.IndexByte(t.src[off:], '\n'); i >= 0 {
		return off + i + 1
	}
	return len(t.src)
}

// indentAt counts the spaces that start the line beginning at off.
func (t *text) indentAt(off int) int {
	n := 0
	for off+n < len(t.src) && t.src[off+n] == ' ' {
		n++
	}
	return n
}

// blank reports whether the line starting at off holds only whitespace.
func (t *text) blank(off int) bool {
	return len(bytes.TrimSpace(t.src[off:t.lineEnd(off)])) == 0
}

// onlySpaceBefore reports whether off is the first non-space character of its line.
func (t *text) onlySpaceBefore(off int) bool {
	return len(bytes.Trim(t.src[t.lineStart(off):off], " ")) == 0
}

// ext is the bytes a YAML node is written in: from its first character (after an anchor or tag) to just after its last,
// before any trailing spaces or comment.
type ext struct{ start, end int }

// measurer finds every node's extent, since yaml reports start positions only.
type measurer struct {
	t      *text
	ext    map[*yaml.Node]ext
	parent map[*yaml.Node]*yaml.Node
}

func measure(t *text, doc *yaml.Node) (*measurer, error) {
	m := &measurer{t: t, ext: map[*yaml.Node]ext{}, parent: map[*yaml.Node]*yaml.Node{}}
	for _, c := range doc.Content {
		m.parent[c] = doc
		if err := m.node(c, -1, false); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// node measures n and everything in it. indent is the indentation of the block collection holding n, which a block
// scalar's text must go beyond.
func (m *measurer) node(n *yaml.Node, indent int, flow bool) error {
	start := m.skipProps(m.t.offset(n.Line, n.Column))
	var end int
	switch {
	case n.Kind == yaml.AliasNode:
		if !bytes.HasPrefix(m.t.src[start:], []byte("*"+n.Value)) {
			return m.errAt(start, "can't find the alias")
		}
		end = start + 1 + len(n.Value)
	case n.Kind == yaml.ScalarNode:
		var err error
		if end, err = m.scalar(n, start, indent, flow); err != nil {
			return err
		}
	case n.Style&yaml.FlowStyle != 0:
		open := m.t.src[start]
		if open != '[' && open != '{' {
			return m.errAt(start, "can't find the flow collection's bracket")
		}
		end = start + 1
		for i, c := range n.Content {
			m.parent[c] = n
			if n.Kind == yaml.MappingNode && i%2 == 1 && isEmpty(c) {
				at := m.skipBlank(end)
				if at < len(m.t.src) && m.t.src[at] == ':' {
					end = at + 1
				}
				m.ext[c] = ext{end, end} // {a:, b} or {a, b}: a has no value
				continue
			}
			if err := m.node(c, indent, true); err != nil {
				return err
			}
			end = max(end, m.ext[c].end)
		}
		var err error
		if end, err = m.closer(end, map[byte]byte{'[': ']', '{': '}'}[open]); err != nil {
			return err
		}
	default:
		inner := m.blockIndent(n)
		for i := 0; i < len(n.Content); i++ {
			c := n.Content[i]
			m.parent[c] = n
			if n.Kind == yaml.MappingNode && i%2 == 1 && isEmpty(c) {
				end = m.ext[n.Content[i-1]].end
				colon := bytes.IndexByte(m.t.src[end:], ':')
				if colon < 0 {
					return m.errAt(end, "can't find the key's colon")
				}
				end += colon + 1
				m.ext[c] = ext{end, end} // a key with no value: the value would go right after its colon
				continue
			}
			if err := m.node(c, inner, false); err != nil {
				return err
			}
			end = m.ext[c].end
		}
		if len(n.Content) == 0 {
			end = start
		}
	}
	m.ext[n] = ext{start, end}
	return nil
}

func isEmpty(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0 && n.Value == "" && n.Anchor == ""
}

// blockIndent is the indentation of a block collection's entries: its keys' column, or its dashes'.
func (m *measurer) blockIndent(n *yaml.Node) int {
	if len(n.Content) == 0 {
		return n.Column - 1
	}
	first := m.skipProps(m.t.offset(n.Content[0].Line, n.Content[0].Column))
	if n.Kind == yaml.SequenceNode {
		if dash := m.dash(first); dash >= 0 {
			first = dash
		}
	}
	return first - m.t.lineStart(first)
}

// dash finds the "-" before a block sequence item that starts at off, or -1.
func (m *measurer) dash(off int) int {
	i := off - 1
	for i >= 0 && isSpaceByte(m.t.src[i]) {
		i--
	}
	if i >= 0 && m.t.src[i] == '-' {
		return i
	}
	return -1
}

// skipProps steps over an anchor and a tag, which yaml counts as the start of the node they're on.
func (m *measurer) skipProps(off int) int {
	src := m.t.src
	for off < len(src) && (src[off] == '&' || src[off] == '!') {
		for off < len(src) && !isSpaceByte(src[off]) {
			off++
		}
		off = m.skipBlank(off)
	}
	return off
}

// skipBlank steps over spaces, newlines and comments.
func (m *measurer) skipBlank(off int) int {
	src := m.t.src
	for off < len(src) {
		switch c := src[off]; {
		case isSpaceByte(c):
			off++
		case c == '#':
			off = m.t.lineEnd(off)
		default:
			return off
		}
	}
	return off
}

// closer finds the bracket that ends a flow collection after its last entry, past commas, spaces and comments.
func (m *measurer) closer(off int, want byte) (int, error) {
	for {
		off = m.skipBlank(off)
		if off >= len(m.t.src) {
			return 0, m.errAt(off, "can't find the closing bracket")
		}
		switch m.t.src[off] {
		case ',':
			off++
		case want:
			return off + 1, nil
		default:
			return 0, m.errAt(off, "unexpected text before the closing bracket")
		}
	}
}

func (m *measurer) scalar(n *yaml.Node, start, indent int, flow bool) (int, error) {
	src := m.t.src
	switch {
	case n.Style&yaml.DoubleQuotedStyle != 0:
		for i := start + 1; i < len(src); i++ {
			switch src[i] {
			case '\\':
				i++
			case '"':
				return i + 1, nil
			}
		}
	case n.Style&yaml.SingleQuotedStyle != 0:
		for i := start + 1; i < len(src); i++ {
			if src[i] == '\'' {
				if i+1 < len(src) && src[i+1] == '\'' {
					i++
					continue
				}
				return i + 1, nil
			}
		}
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		return m.blockScalar(start, indent)
	default:
		return m.plain(n, start, flow)
	}
	return 0, m.errAt(start, "can't find the closing quote")
}

// blockScalar ends after the last non-blank line of a | or > scalar's text.
func (m *measurer) blockScalar(start, indent int) (int, error) {
	t := m.t
	header := t.src[start:t.lineEnd(start)]
	if i := bytes.Index(header, []byte(" #")); i >= 0 {
		header = header[:i]
	}
	header = bytes.TrimSpace(header)
	content := -1
	if i := bytes.IndexAny(header, "123456789"); i >= 0 {
		content = indent + int(header[i]-'0')
	}
	end, blankEnd := start+len(header), -1
	for off := t.nextLine(start); off < len(t.src); off = t.nextLine(off) {
		if t.blank(off) {
			blankEnd = t.lineEnd(off)
			continue
		}
		in := t.indentAt(off)
		if content < 0 {
			if in <= indent {
				break
			}
			content = in
		}
		if in < content {
			break
		}
		end, blankEnd = t.lineEnd(off), -1
	}
	if bytes.Contains(header, []byte("+")) && blankEnd > end {
		end = blankEnd // |+ keeps its trailing blank lines as text
	}
	return end, nil
}

// plain ends a plain scalar on its line, at a comment, a ": " or, in flow style, at a flow indicator. A plain scalar folded
// over several lines is followed until its lines join up to its value.
func (m *measurer) plain(n *yaml.Node, start int, flow bool) (int, error) {
	t := m.t
	if n.Value == "" {
		return start, nil
	}
	lineEnd := func(from int) int {
		end, le := from, t.lineEnd(from)
		for i := from; i < le; i++ {
			c := t.src[i]
			if c == '#' && i > from && isSpaceByte(t.src[i-1]) ||
				c == ':' && (i+1 == le || isSpaceByte(t.src[i+1]) || flow && strings.IndexByte(",[]{}", t.src[i+1]) >= 0) ||
				flow && strings.IndexByte(",[]{}", c) >= 0 {
				break
			}
			if !isSpaceByte(c) {
				end = i + 1
			}
		}
		return end
	}
	end := lineEnd(start)
	got := string(t.src[start:end])
	if got == n.Value {
		return end, nil
	}
	breaks := 0
	for off := t.nextLine(start); off < len(t.src) && len(got) < len(n.Value); off = t.nextLine(off) {
		if t.blank(off) {
			breaks++
			continue
		}
		from := off + t.indentAt(off)
		e := lineEnd(from)
		if e == from {
			break
		}
		sep := " "
		if breaks > 0 {
			sep = strings.Repeat("\n", breaks)
		}
		got, end, breaks = got+sep+string(t.src[from:e]), e, 0
		if got == n.Value {
			return end, nil
		}
	}
	return 0, m.errAt(start, "can't find where the value ends")
}

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func (m *measurer) errAt(off int, msg string) error {
	line := bytes.Count(m.t.src[:min(off, len(m.t.src))], []byte("\n")) + 1
	return fmt.Errorf("line %d: %s", line, msg)
}

var errNoExtent = errors.New("not measured")

func (m *measurer) of(n *yaml.Node) (ext, error) {
	e, ok := m.ext[n]
	if !ok {
		return ext{}, errNoExtent
	}
	return e, nil
}
