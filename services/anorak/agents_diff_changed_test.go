// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/services/gitdiff"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var changedPatch = "diff --git a/old.go b/new.go\n" +
	"similarity index 80%\nrename from old.go\nrename to new.go\nindex 1111111..2222222 100644\n--- a/old.go\n+++ b/new.go\n" +
	"@@ -1,4 +1,5 @@\n package main\n-var a = 1\n+var a = 2\r\n+var b = 3\r\n \n // end\n" +
	"@@ -10,3 +11,4 @@ func run() {\n \tx := 1\n+\t" + strings.Repeat("y", 100*1024) + "\n \treturn\n-}\n\\ No newline at end of file\n+}\n\\ No newline at end of file\n" +
	"@@ -20 +22 @@\n-z\n+@@ not a header\n"

// typeChangePatch is a link that became a file: the link's patch, then the file's, for one path.
const typeChangePatch = "diff --git a/l b/l\ndeleted file mode 120000\nindex 1111111..0000000\n--- a/l\n+++ /dev/null\n@@ -1 +0,0 @@\n-target\n\\ No newline at end of file\n" +
	"diff --git a/l b/l\nnew file mode 100644\nindex 0000000..2222222\n--- /dev/null\n+++ b/l\n@@ -0,0 +1,2 @@\n+a\n+b\n"

// changesAdds are the new line numbers Changes' own parser marks added, in the first file as Changes renders it.
func changesAdds(t *testing.T, patch string) [][2]int {
	diff, err := gitdiff.ParsePatch(t.Context(), 1000, setting.Git.MaxGitDiffLineCharacters, 1, strings.NewReader(patch), "")
	require.NoError(t, err)
	require.NotEmpty(t, diff.Files)
	a := newAddedLines(fileRowsLines)
	for _, section := range diff.Files[0].Sections {
		for _, line := range section.Lines {
			if line.Type == gitdiff.DiffLineAdd {
				a.add(line.RightIdx)
			}
		}
	}
	return a.ranges
}

func writtenBy(t *testing.T, patch string, size, until int) *addedLines {
	a := newAddedLines(until)
	for p := patch; p != ""; {
		chunk := p[:min(size, len(p))]
		n, err := a.Write([]byte(chunk))
		require.NoError(t, err)
		require.Equal(t, len(chunk), n)
		p = p[len(chunk):]
	}
	return a
}

func TestAddedLines(t *testing.T) {
	want := [][2]int{{2, 3}, {12, 12}, {14, 14}, {22, 22}}
	assert.Equal(t, want, changesAdds(t, changedPatch), "Changes' parser agrees")
	for _, size := range []int{1, 7, 4096, len(changedPatch)} { // however git's writes split the patch
		assert.Equal(t, want, writtenBy(t, changedPatch, size, fileRowsLines).ranges, "written %d bytes at a time", size)
	}
	assert.Equal(t, [][2]int{{2, 3}, {12, 12}}, writtenBy(t, changedPatch, 4096, 12).ranges, "lines past the shown ones aren't kept")

	assert.Empty(t, changesAdds(t, typeChangePatch), "Changes renders the first patch of a type change")
	none, err := json.Marshal(writtenBy(t, typeChangePatch, 5, fileRowsLines).ranges)
	require.NoError(t, err)
	assert.JSONEq(t, "[]", string(none), "and so do the bars: none, an empty list")

	added := "diff --git a/n b/n\nnew file mode 100644\n--- /dev/null\n+++ b/n\n@@ -0,0 +1,2 @@\n+a\n+b\n"
	assert.Equal(t, [][2]int{{1, 2}}, writtenBy(t, added, 3, fileRowsLines).ranges, "an added file is all new")

	bad := writtenBy(t, "diff --git a/n b/n\n--- a/n\n+++ b/n\n@@ -1,2 +x @@\n+a\n", 4096, fileRowsLines)
	assert.True(t, bad.bad, "a header that doesn't parse")
	assert.Empty(t, bad.ranges)
}
