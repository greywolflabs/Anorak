// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/translation"
	"gitea.dev/services/gitdiff"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const rowsPatch = `diff --git a/main.go b/main.go
index 1111111..2222222 100644
--- a/main.go
+++ b/main.go
@@ -1,3 +1,3 @@
 package main
-var page = "<script>alert(1)</script>"
+var page = "<script>alert(2)</script>"
 // end
@@ -40,2 +40,3 @@ func run() { // it's <b>
 	x := 1
+	y := 2
 	return
`

func parsedRows(t *testing.T, patch string, maxLines int) ([]*AgentDiffRow, bool) {
	diff, err := gitdiff.ParsePatch(t.Context(), maxLines, setting.Git.MaxGitDiffLineCharacters, 1, strings.NewReader(patch), "")
	require.NoError(t, err)
	require.Len(t, diff.Files, 1)
	return diffFileRows(diff.Files[0], translation.MockLocale{})
}

func TestDiffFileRows(t *testing.T) {
	rows, cut := parsedRows(t, rowsPatch, maxPatchLines)
	assert.False(t, cut)
	kinds := make([]string, 0, len(rows))
	for _, r := range rows {
		kinds = append(kinds, r.Kind)
	}
	assert.Equal(t, []string{"hunk", "ctx", "del", "add", "ctx", "hunk", "ctx", "add", "ctx"}, kinds)
	assert.Nil(t, rows[0].Gap, "the first hunk starts at line 1")
	assert.Equal(t, [2]int{2, 0}, [2]int{rows[2].Old, rows[2].New})
	assert.Equal(t, [2]int{0, 2}, [2]int{rows[3].Old, rows[3].New})
	assert.Equal(t, [2]int{41, 42}, [2]int{rows[8].Old, rows[8].New})

	for _, r := range rows[2:4] {
		assert.NotContains(t, string(r.HTML), "<script>", "source text is escaped")
		assert.Contains(t, string(r.HTML), `<span class="`, "and coloured")
	}
	assert.Contains(t, string(rows[2].HTML), `<span class="removed-code">1</span>`, "the changed word is marked")
	assert.Contains(t, string(rows[3].HTML), `<span class="added-code">2</span>`)
	assert.NotContains(t, string(rows[1].HTML), "\n")

	assert.Equal(t, &AgentDiffGap{LastLeft: 3, LastRight: 3, Left: 40, Right: 40, LeftSize: 2, RightSize: 3, Expand: "updown"}, rows[5].Gap,
		"36 hidden lines unfold from either end")
	assert.Equal(t, "@@ -40,2 +40,3 @@ func run() { // it&#39;s &lt;b&gt;", string(rows[5].HTML), "a header is escaped once, as every row is")

	_, cut = parsedRows(t, rowsPatch, 4)
	assert.True(t, cut, "past the line cap")
	rows, _ = parsedRows(t, rowsPatch, 4)
	for _, r := range rows {
		assert.Nil(t, r.Gap, "a cut file unfolds nothing")
	}
}

func TestDiffLinesSection(t *testing.T) {
	var file strings.Builder
	for range 60 {
		file.WriteString("x := 1\n")
	}
	gap := gitdiff.BlobExcerptOptions{LastLeft: 3, LastRight: 3, LeftIndex: 40, RightIndex: 40, LeftHunkSize: 2, RightHunkSize: 3, Direction: "up"}
	require.True(t, validDiffGap(gap))
	section, err := gitdiff.BuildBlobExcerptDiffSection("main.go", strings.NewReader(file.String()), gap)
	require.NoError(t, err)
	rows := sectionRows(section, true, translation.MockLocale{})
	require.Len(t, rows, 21, "the gap left, then 20 lines")
	assert.Equal(t, &AgentDiffGap{LastLeft: 3, LastRight: 3, Left: 20, Right: 20, LeftSize: 22, RightSize: 23, Expand: "single"}, rows[0].Gap)
	assert.Equal(t, [3]any{"ctx", 20, 20}, [3]any{rows[1].Kind, rows[1].Old, rows[1].New})

	for _, bad := range []gitdiff.BlobExcerptOptions{
		{LastLeft: 3, LastRight: 3, LeftIndex: 40, RightIndex: 40, Direction: "sideways"},
		{LastLeft: -1, LastRight: -1, LeftIndex: 40, RightIndex: 40, Direction: "up"},
		{LastLeft: 3, LastRight: 3, LeftIndex: 3, RightIndex: 3, Direction: "down"},
		{LastLeft: 3, LastRight: 5, LeftIndex: 40, RightIndex: 1000000, Direction: "down"},
	} {
		assert.False(t, validDiffGap(bad), "%+v", bad)
	}
}
