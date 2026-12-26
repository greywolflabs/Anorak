// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"

	"github.com/stretchr/testify/assert"
)

func TestApplySuggestionText(t *testing.T) {
	suggestion := func(blob string, line, end int, newLines ...string) *anorak_model.PullSuggestion {
		s := &anorak_model.PullSuggestion{Line: line, EndLine: end, NewLines: newLines}
		s.OldLines, s.BeforeLines, s.AfterLines = suggestionContext(suggestionLines(blob), line, end)
		return s
	}
	for _, c := range []struct {
		name, blob string
		s          func(blob string) *anorak_model.PullSuggestion
		want       string
	}{
		{"one line", "a\nb\nc\n", func(b string) *anorak_model.PullSuggestion { return suggestion(b, 2, 2, "B") }, "a\nB\nc\n"},
		{"a range, more lines", "a\nb\nc\nd\n", func(b string) *anorak_model.PullSuggestion { return suggestion(b, 2, 3, "x", "y", "z") }, "a\nx\ny\nz\nd\n"},
		{"lines removed", "a\nb\nc\n", func(b string) *anorak_model.PullSuggestion { return suggestion(b, 1, 2) }, "c\n"},
		{"CRLF kept", "a\r\nb\r\nc\r\n", func(b string) *anorak_model.PullSuggestion { return suggestion(b, 2, 2, "B", "C\r") }, "a\r\nB\r\nC\r\nc\r\n"},
		{"no last newline kept", "a\nb", func(b string) *anorak_model.PullSuggestion { return suggestion(b, 2, 2, "B") }, "a\nB"},
		{"last line removed, CRLF, no last newline", "a\r\nb", func(b string) *anorak_model.PullSuggestion { return suggestion(b, 2, 2) }, "a"},
		{"file emptied", "a\nb\n", func(b string) *anorak_model.PullSuggestion { return suggestion(b, 1, 2) }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := c.s(c.blob)
			assert.True(t, suggestionFits(suggestionLines(c.blob), s))
			assert.Equal(t, c.want, applySuggestionText(c.blob, s))
		})
	}

	s := suggestion("1\n2\n3\n4\n5\n6\n7\n8\n", 4, 5, "x")
	assert.False(t, suggestionFits(suggestionLines("0\n1\n2\n3\n4\n5\n6\n7\n8\n"), s), "shifted by a line above")
	assert.False(t, suggestionFits(suggestionLines("1\n2\n3\n4\n5\n6\nchanged\n8\n"), s), "context below changed")
	assert.False(t, suggestionFits(suggestionLines("1\n2\n3\n4\nfive\n6\n7\n8\n"), s), "lines changed")
	short := suggestion("1\n2\n", 2, 2, "x")
	assert.False(t, suggestionFits(suggestionLines("1\n2\n3\n"), short), "the file grew past the short context stored")
	assert.False(t, suggestionFits(suggestionLines("1\n"), short), "the file shrank")
}
