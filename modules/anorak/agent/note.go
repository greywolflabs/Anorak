// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxNoteBytes bounds a program's line as Anorak keeps and shows it.
const MaxNoteBytes = 240

var (
	noteANSI   = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	noteError  = regexp.MustCompile(`(?i)^(error|fatal)\s*:\s*`)
	noteEmail  = regexp.MustCompile(`[^\s@<>()"'\[\]]+@[^\s@<>()"'\[\]]+\.[A-Za-z]{2,}`)
	noteURL    = regexp.MustCompile(`(https?://[^\s?#]+)[?#]\S*`)
	noteHome   = regexp.MustCompile(`(?:/home|/Users)/[^\s/]+|/root\b`)
	notePath   = regexp.MustCompile(`(^|[\s"'(=])/[^\s"'),:;]+`)
	noteLabel  = regexp.MustCompile(`(?i)\b(token|[a-z_]*key|secret|password|passwd|pwd|auth[a-z]*|cookie|session|credentials?|account|user(?:name)?|login|email|id)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
	noteBearer = regexp.MustCompile(`(?i)\b(bearer|basic|token)\s+[A-Za-z0-9_\-+/=.]{8,}`)
	noteToken  = regexp.MustCompile(`[A-Za-z0-9_\-+/=.]{16,}`)
	noteDigit  = regexp.MustCompile(`[0-9]`)
	noteLetter = regexp.MustCompile(`[A-Za-z]`)
	noteUpper  = regexp.MustCompile(`[A-Z]`)
)

// ProgramNote is the first line a program wrote, cleaned to show the person it ran for: its colours and any leading
// "Error:" out; an e-mail address, a URL's query, a labelled value (token=, key:, account:), a token-like run and a
// path outside a home folder hidden; a home folder written ~; and cut to MaxNoteBytes. Empty when it wrote nothing.
func ProgramNote(s string) string {
	var line string
	for l := range strings.Lines(noteANSI.ReplaceAllString(s, "")) {
		if line = strings.Join(strings.FieldsFunc(l, invisible), " "); line != "" {
			break
		}
	}
	line = noteError.ReplaceAllString(line, "")
	line = noteEmail.ReplaceAllString(line, "[email]")
	line = noteURL.ReplaceAllString(line, "$1")
	line = noteHome.ReplaceAllString(line, "~")
	line = notePath.ReplaceAllString(line, "$1[path]")
	line = noteLabel.ReplaceAllString(line, "$1$2[hidden]")
	line = noteBearer.ReplaceAllString(line, "$1 [hidden]")
	line = noteToken.ReplaceAllStringFunc(line, func(run string) string {
		mixed := noteDigit.MatchString(run) && noteLetter.MatchString(run) || len(run) >= 24 && noteUpper.MatchString(run)
		if mixed && !strings.HasPrefix(run, "/") { // a path's, not a token
			return "[hidden]"
		}
		return run
	})
	line = strings.ToValidUTF8(line, "")
	if len(line) <= MaxNoteBytes {
		return line
	}
	cut := MaxNoteBytes - len("…")
	for !utf8.RuneStart(line[cut]) {
		cut--
	}
	if i := strings.LastIndexByte(line[:cut], ' '); i > cut/2 {
		cut = i
	}
	return strings.TrimRight(line[:cut], " ") + "…"
}

// ValidNote reports whether a note is one ProgramNote could give: one line of at most MaxNoteBytes, valid UTF-8.
func ValidNote(s string) bool {
	return len(s) <= MaxNoteBytes && utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return invisible(r) && r != ' ' })
}

// invisible is a character that shows as nothing or moves the text around it: a space, a control or a format character.
func invisible(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}
