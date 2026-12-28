// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package versionfile builds https://anorak.sh/version.json, which names production's latest release for Anorak's
// daily update check (modules/updatechecker). It needs nothing beyond the standard library and modules/json, so the
// promote workflow runs it from its own revision whatever the tag it promotes holds.
package versionfile

import (
	"errors"
	"html"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"gitea.dev/modules/json"
)

const (
	// NotesPage is the changelog page on the docs site, whose section for a release is its notes.
	NotesPage = "https://docs.anorak.sh/changelog/"
	// MaxHighlights and MaxHighlightLength bound what an admin is shown from the file.
	MaxHighlights      = 5
	MaxHighlightLength = 80
)

// File is what version.json holds.
type File struct {
	Version    string   `json:"version"`
	Date       string   `json:"date"`
	Notes      string   `json:"notes"`
	Highlights []string `json:"highlights"`
}

var (
	tagPattern  = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$`) // as build/release.ParseTag
	datePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	boldTitle   = regexp.MustCompile(`^\*\*(.+?)\*\*`)
	mdLink      = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	htmlTag     = regexp.MustCompile(`<[^>]*>`)
)

// Build makes the file for TAG from the changelog page's Markdown: its `### <version>` section gives the date, the
// notes address and the highlights. A release without a section gets fallbackDate, the page itself and no highlights.
func Build(tag string, changelog []byte, fallbackDate string) ([]byte, error) {
	if !tagPattern.MatchString(tag) {
		return nil, errors.New("not a release tag: " + tag)
	}
	if !datePattern.MatchString(fallbackDate) {
		return nil, errors.New("not a date: " + fallbackDate)
	}
	version := tag[1:]
	f := File{Version: version, Date: fallbackDate, Notes: NotesPage, Highlights: []string{}}
	if section, ok := findSection(string(changelog), version); ok {
		f.Notes += "#" + slug(version)
		if len(section) > 0 && datePattern.MatchString(strings.TrimSpace(section[0])) {
			f.Date = strings.TrimSpace(section[0])
		}
		f.Highlights = highlights(section)
	}
	b, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// findSection returns the lines after `### <version>` up to the next heading of its level or above, blank lines at
// the start skipped.
func findSection(page, version string) ([]string, bool) {
	lines := strings.Split(strings.ReplaceAll(page, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) != "### "+version {
			continue
		}
		var section []string
		for _, l := range lines[i+1:] {
			if strings.HasPrefix(l, "## ") || strings.HasPrefix(l, "### ") {
				break
			}
			if len(section) == 0 && strings.TrimSpace(l) == "" {
				continue
			}
			section = append(section, l)
		}
		return section, true
	}
	return nil, false
}

// highlights are the bold titles that start the section's top-level bullets, each bullet's wrapped lines joined first
func highlights(section []string) []string {
	var bullets []string
	inBullet := false
	for _, l := range section {
		switch {
		case strings.HasPrefix(l, "- "):
			bullets = append(bullets, strings.TrimPrefix(l, "- "))
			inBullet = true
		case inBullet && strings.HasPrefix(l, "  ") && !strings.HasPrefix(strings.TrimLeft(l, " "), "- ") && strings.TrimSpace(l) != "":
			bullets[len(bullets)-1] += " " + strings.TrimSpace(l)
		default:
			inBullet = false
		}
	}
	out := []string{}
	for _, b := range bullets {
		m := boldTitle.FindStringSubmatch(b)
		if m == nil {
			continue
		}
		if title := plainText(strings.TrimSuffix(strings.TrimSpace(m[1]), ".")); title != "" {
			out = append(out, title)
		}
		if len(out) == MaxHighlights {
			break
		}
	}
	return out
}

// plainText turns a bit of Markdown into one line of plain text of at most MaxHighlightLength characters: links keep
// their text, code marks, emphasis and tags go, entities are decoded and control characters dropped.
func plainText(s string) string {
	s = mdLink.ReplaceAllString(s, "$1")
	s = htmlTag.ReplaceAllString(s, "")
	s = html.UnescapeString(dropMarks(s))
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > MaxHighlightLength {
		s = strings.TrimSpace(string([]rune(s)[:MaxHighlightLength-1])) + "…"
	}
	return s
}

// dropMarks drops Markdown's code and emphasis marks (an _ only at a word's edge, so snake_case stays), keeping what a
// backslash escapes and what code marks hold
func dropMarks(s string) string {
	r := []rune(s)
	var b strings.Builder
	word := func(i int) bool { return i >= 0 && i < len(r) && (unicode.IsLetter(r[i]) || unicode.IsDigit(r[i])) }
	code := false
	for i := 0; i < len(r); i++ {
		switch {
		case r[i] == '`':
			code = !code
		case code:
			b.WriteRune(r[i])
		case r[i] == '\\' && i+1 < len(r) && (unicode.IsPunct(r[i+1]) || unicode.IsSymbol(r[i+1])):
			i++
			b.WriteRune(r[i])
		case r[i] == '*', r[i] == '_' && !(word(i-1) && word(i+1)):
		default:
			b.WriteRune(r[i])
		}
	}
	return b.String()
}

// slug is the heading's anchor as the docs site makes it (github-slugger): lowercased, punctuation but - and _ dropped,
// spaces made -
func slug(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}
