// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package docs

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gitea.dev/modules/indexer/docs/internal"
	"gitea.dev/modules/util"
)

// SnippetPart is a piece of a snippet: plain text, or text the keyword matched. Templates escape both.
type SnippetPart struct {
	Text  string
	Match bool
}

// Snippet cuts about width bytes of a part's text around its first match, marking every match inside, with "…" where
// it cut. Matches must be of this part, in text order.
func Snippet(text string, matches []internal.Match, width int) []SnippetPart {
	matches = slices.DeleteFunc(slices.Clone(matches), func(m internal.Match) bool { // an entry ahead of the stored text
		return m.Start < 0 || m.Start >= m.End || m.End > len(text)
	})
	if len(matches) == 0 {
		return nil
	}
	first := matches[0]
	start := max(0, first.Start-width/3)
	end := min(len(text), start+width)
	start, end = min(wordStart(text, start), first.Start), max(wordEnd(text, end), first.End)

	var parts []SnippetPart
	add := func(s string, match bool) {
		if s = collapseSpaces(s); s != "" {
			parts = append(parts, SnippetPart{Text: s, Match: match})
		}
	}
	if start > 0 {
		add("…", false)
	}
	at := start
	for _, m := range matches {
		if m.Start < at || m.End > end {
			continue
		}
		add(text[at:m.Start], false)
		add(text[m.Start:m.End], true)
		at = m.End
	}
	add(text[at:end], false)
	if end < len(text) {
		add("…", false)
	}
	return parts
}

// wordStart moves i back to a rune boundary, and forward past a partial word unless that would pass the match.
func wordStart(s string, i int) int {
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	if i == 0 {
		return 0
	}
	for j := i; j < len(s) && j < i+24; {
		r, size := utf8.DecodeRuneInString(s[j:])
		if unicode.IsSpace(r) {
			return j + size
		}
		j += size
	}
	return i
}

// wordEnd moves i back to a rune boundary and the end of the last whole word, unless that word is very long.
func wordEnd(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	for j := i; j > 0 && j > i-24; {
		r, size := utf8.DecodeLastRuneInString(s[:j])
		if unicode.IsSpace(r) {
			return j - size
		}
		j -= size
	}
	return i
}

// collapseSpaces turns runs of white space, line breaks included, into one space.
func collapseSpaces(s string) string {
	words := strings.Fields(s)
	if len(words) == 0 {
		return util.Iif(s == "", "", " ")
	}
	out := strings.Join(words, " ")
	if r, _ := utf8.DecodeRuneInString(s); unicode.IsSpace(r) {
		out = " " + out
	}
	if r, _ := utf8.DecodeLastRuneInString(s); unicode.IsSpace(r) {
		out += " "
	}
	return out
}
