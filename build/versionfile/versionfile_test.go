// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package versionfile

import (
	"os"
	"strings"
	"testing"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func build(t *testing.T, tag, page string) File {
	t.Helper()
	b, err := Build(tag, []byte(page), "2027-01-02")
	require.NoError(t, err)
	var f File
	require.NoError(t, json.Unmarshal(b, &f))
	return f
}

func TestBuildFromTheRealChangelog(t *testing.T) {
	page, err := os.ReadFile("../../docs/site/src/content/docs/changelog.md")
	require.NoError(t, err)
	assert.Equal(t, File{
		Version:    "0.3.0-beta.4",
		Date:       "2026-12-26",
		Notes:      "https://docs.anorak.sh/changelog/#030-beta4",
		Highlights: []string{"Preview behind any reverse proxy"},
	}, build(t, "v0.3.0-beta.4", string(page)))
}

func TestBuildFromSamples(t *testing.T) {
	page := `## Released

### 1.2.0

2026-12-30

- **A title that wraps
  over two lines.** And its text,
  on two lines too.
- A bullet without a bold title.
- **` + "`code`" + ` and [a link](/x/) &lt;/&gt; <b>tag</b>**, then text
  - **A nested bullet** is no title
- **Three.** x
- **Four.** x
- **Five.** x
- **Six.** x
- **` + strings.Repeat("long ", 20) + `**

### 1.1.0

- **Next section.** x
`
	f := build(t, "v1.2.0", page)
	assert.Equal(t, "2026-12-30", f.Date)
	assert.Equal(t, "https://docs.anorak.sh/changelog/#120", f.Notes)
	assert.Equal(t, []string{"A title that wraps over two lines", "code and a link </> tag", "Three", "Four", "Five"}, f.Highlights)

	f = build(t, "v1.1.0", page)
	assert.Equal(t, "2027-01-02", f.Date, "a section without a date takes the tag's")
	assert.Equal(t, []string{"Next section"}, f.Highlights)

	f = build(t, "v1.0.0-rc.1", page)
	assert.Equal(t, File{Version: "1.0.0-rc.1", Date: "2027-01-02", Notes: "https://docs.anorak.sh/changelog/", Highlights: []string{}}, f)

	b, err := Build("v1.0.0-rc.1", []byte(page), "2027-01-02")
	require.NoError(t, err)
	assert.Contains(t, string(b), `"highlights":[]`, "never null")

	assert.Len(t, []rune(plainText(strings.Repeat("long ", 20))), MaxHighlightLength)
	assert.Equal(t, `A faster upgrade, snake_case and a * star`, plainText(`A *faster* _upgrade_, snake_case and a \* star`))
	assert.Equal(t, "Use a*b_ in code", plainText("Use `a*b_` in *code*"))

	_, err = Build("v1.2", []byte(page), "2027-01-02")
	assert.Error(t, err)
}
