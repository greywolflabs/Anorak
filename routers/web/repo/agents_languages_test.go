// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"os"
	"strings"
	"testing"

	"gitea.dev/modules/json"

	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMenuLanguagesColourInChat: every word the code box menu can write picks, in the chat, the lexer its line in
// web_src/js/modules/prompt-editor/menu-languages.json names, the way goldmark-highlighting looks a fence's word up; the
// editor's side is language-menu.test.ts. So a box is coloured the same before and after sending (rule 12).
func TestMenuLanguagesColourInChat(t *testing.T) {
	buf, err := os.ReadFile("../../../web_src/js/modules/prompt-editor/menu-languages.json")
	require.NoError(t, err)
	var manifest struct {
		Offered []struct {
			Editor string `json:"editor"`
			Word   string `json:"word"`
			Chroma string `json:"chroma"`
		} `json:"offered"`
	}
	require.NoError(t, json.Unmarshal(buf, &manifest))
	require.NotEmpty(t, manifest.Offered)
	for _, lang := range manifest.Offered {
		lexer := lexers.Get(lang.Word)
		if assert.NotNil(t, lexer, "%s: no lexer for %q", lang.Editor, lang.Word) {
			assert.Equal(t, lang.Chroma, lexer.Config().Name, "%s: %q", lang.Editor, lang.Word)
		}
		assert.False(t, strings.ContainsAny(lang.Word, " \t`"), "%s: %q isn't one fence word", lang.Editor, lang.Word)
	}
	html, ok := renderPersonText(personTextContext(t), 7, "```go\nfunc main() {}\n```")
	require.True(t, ok)
	assert.Contains(t, html, `class="chroma language-go"`)
	assert.Contains(t, html, `<span class="kd">func</span>`, "the chat colours a fence by its word")
}
