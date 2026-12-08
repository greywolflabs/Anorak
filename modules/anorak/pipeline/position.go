// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Point is a node's spot on the canvas: X from the canvas's centre line to the card's left edge, Y from the top of the
// first node row, both in unscaled pixels.
type Point struct {
	X int `json:"x"`
	Y int `json:"y"`
}

const (
	MaxPointX = 4000
	MaxPointY = 8000
)

func (p Point) valid() bool {
	return p.X >= -MaxPointX && p.X <= MaxPointX && p.Y >= 0 && p.Y <= MaxPointY
}

func (p Point) marker() string {
	return fmt.Sprintf("# anorak:at %d,%d", p.X, p.Y)
}

var markerPattern = regexp.MustCompile(`^ *# anorak:at (-?[0-9]{1,5}),([0-9]{1,5}) *\r?$`)

func parseMarker(line string) (Point, bool) {
	m := markerPattern.FindStringSubmatch(line)
	if m == nil {
		return Point{}, false
	}
	x, _ := strconv.Atoi(m[1])
	y, _ := strconv.Atoi(m[2])
	p := Point{x, y}
	return p, p.valid()
}

// markers are the starts of the marker lines a job key owns: those among the comment lines right above the key's line at
// its column, nearest first. key is the offset of the key's first character.
func (t *text) markers(key int) []int {
	if !t.onlySpaceBefore(key) {
		return nil
	}
	col := key - t.lineStart(key)
	var out []int
	for at := t.lineStart(key); at > 0; {
		prev := t.lineStart(at - 1)
		if !t.comment(prev) || t.indentAt(prev) != col {
			break
		}
		if markerPattern.Match(t.src[prev:t.lineEnd(prev)]) {
			out = append(out, prev)
		}
		at = prev
	}
	return out
}

// position is the spot the nearest well-formed owned marker gives, or nil.
func (t *text) position(key int) *Point {
	if key < 0 {
		return nil
	}
	for _, at := range t.markers(key) {
		if p, ok := parseMarker(string(t.src[at:t.lineEnd(at)])); ok {
			return &p
		}
	}
	return nil
}

// keyStart is where a block job's key is written, or -1 when it can't be found.
func (t *text) keyStart(k *yaml.Node) int {
	if k.Line < 1 || k.Line > len(t.lines) {
		return -1
	}
	return t.offset(k.Line, k.Column)
}

func (e *editor) dropMarkers(key int) {
	for _, at := range e.t.markers(key) {
		e.splice(at, e.t.nextLine(at), "")
	}
}

// SetPositions writes the canvas spot of each node in at, as a comment line right above its key that replaces the ones
// it had. The rest of the file stays byte for byte.
func SetPositions(content []byte, at map[string]Point) ([]byte, error) {
	e, err := open(content, "jobs")
	if err != nil {
		return nil, err
	}
	if err := e.block(e.jobs); err != nil {
		return nil, err
	}
	for _, id := range slices.Sorted(maps.Keys(at)) {
		p := at[id]
		e.field = "jobs." + id
		if !p.valid() {
			return nil, fmt.Errorf("%s: a canvas spot must be within ±%d across and 0 to %d down", id, MaxPointX, MaxPointY)
		}
		k, _, _, err := e.job(id)
		if err != nil {
			return nil, err
		}
		key := e.m.ext[k].start
		if !e.t.onlySpaceBefore(key) {
			return nil, e.refuse("shares its line with other YAML")
		}
		e.dropMarkers(key)
		line := e.t.lineStart(key)
		e.splice(line, line, strings.Repeat(" ", key-line)+p.marker()+e.t.nl)
	}
	out, err := e.finish()
	if err != nil {
		return nil, err
	}
	return out, checkPositions(e.graph, out, at, false)
}

// ClearPositions removes every node's canvas spot, so the canvas lays the file out by itself again.
func ClearPositions(content []byte) ([]byte, error) {
	e, err := open(content, "jobs")
	if err != nil {
		return nil, err
	}
	if e.jobs.Style&yaml.FlowStyle != 0 {
		return content, nil // a flow mapping has no lines to hold a spot
	}
	for i := 0; i < len(e.jobs.Content); i += 2 {
		e.dropMarkers(e.m.ext[e.jobs.Content[i]].start)
	}
	out, err := e.finish()
	if err != nil {
		return nil, err
	}
	return out, checkPositions(e.graph, out, nil, true)
}

// checkPositions makes sure out places the nodes of before as at says, and moves no other node unless cleared.
func checkPositions(before *Graph, out []byte, at map[string]Point, cleared bool) error {
	g, _ := ParseGraph("", out)
	if g == nil || len(g.Nodes) != len(before.Nodes) {
		return errors.New("the canvas spots couldn't be written")
	}
	for i, n := range g.Nodes {
		if n.ID != before.Nodes[i].ID {
			return errors.New("the canvas spots couldn't be written")
		}
		want := before.Nodes[i].At
		if p, ok := at[n.ID]; ok {
			want = &p
		} else if cleared {
			want = nil
		}
		if (n.At == nil) != (want == nil) || n.At != nil && *n.At != *want {
			return fmt.Errorf("the canvas spot of %s couldn't be written", n.ID)
		}
	}
	return nil
}

// stripMarkers drops the marker lines from the comment lines that open a node's text, for the Edit in YAML pane.
func stripMarkers(text string) string {
	lines := strings.Split(text, "\n")
	out := lines[:0]
	head := true
	for _, l := range lines {
		head = head && strings.HasPrefix(strings.TrimSpace(l), "#")
		if head && markerPattern.MatchString(l) {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// keepMarker puts marker right above the key line of a node's text, unless the text gives the node a spot of its own: a
// well-formed marker among the comment lines right above the key at its indentation, as the file reads it.
func keepMarker(text, marker string) string {
	lines := strings.Split(text, "\n")
	key := slices.IndexFunc(lines, func(l string) bool {
		t := strings.TrimSpace(l)
		return t != "" && !strings.HasPrefix(t, "#")
	})
	if key < 0 {
		return text
	}
	indent := lines[key][:len(lines[key])-len(strings.TrimLeft(lines[key], " "))]
	for j := key - 1; j >= 0; j-- {
		l := lines[j]
		if !strings.HasPrefix(l, indent+"#") {
			break
		}
		if _, ok := parseMarker(l); ok {
			return text
		}
	}
	return strings.Join(slices.Insert(lines, key, indent+marker), "\n")
}
