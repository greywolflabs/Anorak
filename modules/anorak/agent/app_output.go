// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bytes"
	"regexp"
	"strings"
	"unicode"
)

// terminalEscape is what a program writes to colour text, move the cursor or name its window.
var terminalEscape = regexp.MustCompile(`\x1b\[[0-9;:?<=>]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?|\x1b[ -/]*[0-~]`)

// PlainOutput is what a host kept of a program's output as text to read: without terminal escapes and control
// characters, a line written over with carriage returns as it ended, and without the line a full record starts in, as
// redaction can't know half a secret.
func PlainOutput(b []byte) string {
	if len(b) >= MaxAppOutput {
		i := bytes.IndexAny(b, "\r\n")
		if i < 0 {
			return ""
		}
		b = b[i+1:]
	}
	text := terminalEscape.ReplaceAllString(strings.ToValidUTF8(string(b), "\uFFFD"), "")
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		l = strings.TrimRight(l, "\r")
		l = l[strings.LastIndexByte(l, '\r')+1:]
		lines[i] = strings.Map(func(r rune) rune {
			if r != '\t' && unicode.IsControl(r) {
				return -1
			}
			return r
		}, l)
	}
	return strings.Join(lines, "\n")
}

// OutputTail is the last limit bytes of an output, from the start of a line when it has one there.
func OutputTail(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := s[len(s)-limit:]
	if s[len(s)-limit-1] != '\n' {
		if _, rest, ok := strings.Cut(cut, "\n"); ok && rest != "" {
			return rest
		}
	}
	return strings.ToValidUTF8(cut, "")
}
