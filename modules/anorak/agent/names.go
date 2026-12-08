// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// TaskRefPrefix is the namespace only the server writes. The pre-receive hook refuses every push to it.
const TaskRefPrefix = "refs/anorak/"

// UpstreamRefPrefix is where an imported repo keeps its upstream's branches, which only the server writes too.
const UpstreamRefPrefix = "refs/upstream/"

// PushAttemptEnv carries, from the git HTTP handler to the pre-receive hook, the attempt whose push token made the
// push. Only the server sets it.
const PushAttemptEnv = "ANORAK_AGENT_ATTEMPT"

const maxSlugBytes = 40

// MaxTaskTitle is how many characters a task's title has at most.
const MaxTaskTitle = 80

var (
	titleMarkers = regexp.MustCompile(`^(?:#+|>|[-*+](?: \[[ xX]\])?|\d+[.)])\s+`)
	titleLinks   = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	titleMarks   = strings.NewReplacer("**", "", "~~", "", "`", "") // not __, which names like __init__ hold
)

func TaskRef(index int64) string {
	return TaskRefPrefix + "tasks/" + strconv.FormatInt(index, 10)
}

// Slug lowercases title and turns each run of characters outside a-z and 0-9 into one dash, at most 40 bytes.
func Slug(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		} else {
			dash = true
		}
		if b.Len() >= maxSlugBytes {
			break
		}
	}
	return strings.TrimSuffix(b.String()[:min(b.Len(), maxSlugBytes)], "-")
}

// TaskBranch is the branch a task's first build turn creates.
// MaxShortTitle bounds the title an agent gives its task with set_title.
const MaxShortTitle = 60

// ShortTitle is an agent's title as a task keeps it: one line, spaces collapsed, cut to MaxShortTitle characters;
// empty for the marker of a title the turn's budget omitted.
func ShortTitle(s string) string {
	if IsOmitted(s) {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > MaxShortTitle {
		s = strings.TrimSpace(string(r[:MaxShortTitle]))
	}
	return s
}

// MaxHeadline bounds an agent's set_headline.
const MaxHeadline = 80

// CleanLine is text as one line for a list: control and bidirectional formatting characters dropped, spaces
// collapsed.
func CleanLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// ShortHeadline is an agent's headline as a task keeps it: CleanLine, cut to MaxHeadline characters; empty for the
// marker of a headline the turn's budget omitted.
func ShortHeadline(s string) string {
	if s = CleanLine(s); IsOmitted(s) {
		return ""
	}
	if r := []rune(s); len(r) > MaxHeadline {
		s = strings.TrimSpace(string(r[:MaxHeadline]))
	}
	return s
}

func TaskBranch(index int64, title string) string {
	branch := "task/" + strconv.FormatInt(index, 10)
	if slug := Slug(title); slug != "" {
		branch += "-" + slug
	}
	return branch
}

// TitleFromText names a task after the first line of its instruction outside code that has a letter or digit, as
// read: markdown's markers, emphasis and link targets dropped, spaces collapsed, cut at a word to at most 80
// characters with the ellipsis; fallback when no line has one.
func TitleFromText(text, fallback string) string {
	fenced := false
	for line := range strings.Lines(text) {
		line = strings.Join(strings.Fields(line), " ")
		if fence := line[:min(len(line), 3)]; (fence == "```" || fence == "~~~") && !strings.Contains(line[3:], fence) {
			fenced = !fenced
			continue
		}
		if fenced {
			continue
		}
		for prev := ""; prev != line; {
			prev, line = line, titleMarkers.ReplaceAllString(line, "")
		}
		line = strings.TrimSpace(titleMarks.Replace(titleLinks.ReplaceAllString(line, "$1")))
		if strings.IndexFunc(line, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) < 0 {
			continue
		}
		runes := []rune(line)
		if len(runes) <= MaxTaskTitle {
			return line
		}
		cut := runes[:MaxTaskTitle-1]
		if i := strings.LastIndex(string(cut), " "); i >= len(string(cut))/2 {
			cut = []rune(string(cut)[:i])
		}
		return strings.TrimRight(string(cut), " .,;:-") + "…"
	}
	return fallback
}
