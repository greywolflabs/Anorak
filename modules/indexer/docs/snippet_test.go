// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package docs

import (
	"strings"
	"testing"
	"unicode/utf8"

	"gitea.dev/modules/indexer/docs/internal"

	"github.com/stretchr/testify/assert"
)

func TestSnippet(t *testing.T) {
	text := "Before.\n\nIf the check stays red, start the <b>rollback</b>: scale to zero, then rollback again. After that much more text follows here."
	at := func(word string, n int) internal.Match {
		i := -1
		for range n {
			i += 1 + strings.Index(text[i+1:], word)
		}
		return internal.Match{Start: i, End: i + len(word)}
	}
	parts := Snippet(text, []internal.Match{at("rollback", 1), at("rollback", 2)}, 80)
	var b strings.Builder
	matched := 0
	for _, p := range parts {
		if p.Match {
			matched++
			assert.Equal(t, "rollback", p.Text)
			b.WriteString("[" + p.Text + "]")
			continue
		}
		b.WriteString(p.Text)
	}
	assert.Equal(t, 2, matched)
	assert.Equal(t, "…stays red, start the <b>[rollback]</b>: scale to zero, then [rollback] again.…", b.String())

	assert.Nil(t, Snippet(text, nil, 80))
	assert.Nil(t, Snippet("short", []internal.Match{{Start: 10, End: 18}}, 80), "matches past the text are left out")

	multi := "ééééé ééééé rollback ééééé"
	i := strings.Index(multi, "rollback")
	parts = Snippet(multi, []internal.Match{{Start: i, End: i + 8}}, 9)
	for _, p := range parts {
		assert.True(t, utf8.ValidString(p.Text), "cuts on rune boundaries")
	}
}
