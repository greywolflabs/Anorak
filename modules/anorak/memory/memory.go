// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package memory is the agents' memory of docs/anorak/agents.md ("Memory"), modelled on Hermes Agent's: short notes
// of entries, each note bounded in characters, that agents change with add, replace and remove.
package memory

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Note is one of the owner's notes, or a repo's shared one.
type Note string

const (
	NoteUser   Note = "user"   // USER.md: the owner's profile and how they like work done, for every repo
	NoteMemory Note = "memory" // MEMORY.md: global notes, for every repo
	NoteRepo   Note = "repo"   // the repo's own MEMORY.md, in its store: how everyone works in it
	NoteMine   Note = "mine"   // the owner's own note of a repo, repos/<repo id>.md in their store
)

// LegacyLimit is every note's size before a person's own note of a repo took 1,000, which an older agent host's saves of
// it keep.
const LegacyLimit = 5000

// Limit is a note's size in characters.
func (n Note) Limit() int {
	if n == NoteMine {
		return 1000
	}
	return LegacyLimit
}

// Valid reports whether n is a note.
func (n Note) Valid() bool {
	return n == NoteUser || n == NoteMemory || n == NoteRepo || n == NoteMine
}

// OfRepo reports whether the note is a repo's, which a repo ID names.
func (n Note) OfRepo() bool {
	return n == NoteRepo || n == NoteMine
}

// Separator is the line between two entries.
const Separator = "\n§\n"

// Entries are a note's entries, in order, empty ones left out.
func Entries(text string) []string {
	var entries []string
	for e := range strings.SplitSeq("\n"+strings.ReplaceAll(text, "\r\n", "\n")+"\n", Separator) { // a § line at either end separates nothing
		if e = strings.TrimSpace(e); e != "" {
			entries = append(entries, e)
		}
	}
	return entries
}

// Join is the note of entries.
func Join(entries []string) string {
	if len(entries) == 0 {
		return ""
	}
	return strings.Join(entries, Separator) + "\n"
}

// Size is a note's size in characters, as its limit counts it.
func Size(entries []string) int {
	n := 0
	for i, e := range entries {
		if i > 0 {
			n += utf8.RuneCountInString(Separator)
		}
		n += utf8.RuneCountInString(e)
	}
	return n
}

// Gauge is a note's usage within limit, as the agent and the owner see it: "MEMORY 67% — 3,350/5,000".
func Gauge(name string, limit int, entries []string) string {
	size := Size(entries)
	return fmt.Sprintf("%s %d%% — %s/%s", name, size*100/limit, thousands(size), thousands(limit))
}

func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Action is a change to a note.
type Action string

const (
	ActionAdd     Action = "add"
	ActionReplace Action = "replace"
	ActionRemove  Action = "remove"
)

// The refusals of Apply, which the agent reads to try again.
var (
	ErrEmpty     = errors.New("the entry is empty")
	ErrNoMatch   = errors.New("no entry contains that text")
	ErrManyMatch = errors.New("more than one entry contains that text; give more of it")
	ErrFull      = errors.New("the note would be over its limit; replace or remove entries to make room")
	ErrAction    = errors.New("unknown action")
	ErrSeparator = errors.New("an entry can't hold a line of only §, which separates entries")
)

// Apply changes a note's entries: add appends content unless an entry is already the same, replace puts content in
// place of the one entry containing match, and remove drops it. The result must fit limit, so a note over it, as an
// owner's edit or a lower limit can leave it, takes only changes that shrink it.
func Apply(limit int, entries []string, action Action, content, match string) ([]string, error) {
	content, match = strings.TrimSpace(content), strings.TrimSpace(match)
	switch parts := Entries(content); {
	case len(parts) > 1:
		return nil, ErrSeparator
	case len(parts) == 1:
		content = parts[0] // without a § line at either end
	}
	var out []string
	switch action {
	case ActionAdd:
		if content == "" {
			return nil, ErrEmpty
		}
		if slices.Contains(entries, content) {
			return entries, nil
		}
		out = append(append(out, entries...), content)
	case ActionReplace, ActionRemove:
		if match == "" || action == ActionReplace && content == "" {
			return nil, ErrEmpty
		}
		at := -1
		for i, e := range entries {
			if strings.Contains(e, match) {
				if at >= 0 {
					return nil, ErrManyMatch
				}
				at = i
			}
		}
		if at < 0 {
			return nil, ErrNoMatch
		}
		out = append(out, entries[:at]...)
		if action == ActionReplace {
			out = append(out, content)
		}
		out = append(out, entries[at+1:]...)
	default:
		return nil, ErrAction
	}
	if size := Size(out); size > limit && size >= Size(entries) && Join(out) != Join(entries) { // over its limit, a note only shrinks
		return nil, ErrFull
	}
	return out, nil
}
