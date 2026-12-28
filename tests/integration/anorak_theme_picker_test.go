// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/services/webtheme"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakThemePicker: Settings → Appearance draws an admin's own theme files as cards, with the preview colors
// a file gives when they are plain hex colors and the plain preview otherwise, nothing of a file reaches the page
// unescaped, an odd name saves, and THEMES limits the cards.
func TestAnorakThemePicker(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	const odd = `o'dd "na<me>`
	custom := t.TempDir()
	dir := filepath.Join(custom, "public", "assets", "css")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	for name, css := range map[string]string{
		"own": `gitea-theme-meta-info {
	--theme-display-name: "Own";
	--theme-description: "black and green";
	--theme-preview-bg: "#030303";
	--theme-preview-line: "#25521c";
	--theme-preview-text: "#88dc6c";
	--theme-preview-accent: "#88dc6c";
}`,
		"own-halves": `gitea-theme-meta-info {
	--theme-display-name: "Halves";
	--theme-preview-bg: "#14151b";
	--theme-preview-bg-light: "#ffffff";
	--theme-preview-line: "#353748";
	--theme-preview-text: "#e6e6ef";
	--theme-preview-accent: "#925beb";
}`,
		"hostile": `gitea-theme-meta-info {
	--theme-display-name: "<script>alert(1)</script>";
	--theme-description: '"><img src=x onerror=alert(2)>';
	--theme-preview-bg: "#fff;background:url(//evil.example/x)";
	--theme-preview-line: "#fff";
	--theme-preview-text: "expression(alert(3))";
	--theme-preview-accent: '#fff" onmouseover="alert(4)';
}`,
		odd: `:root { --color-body: #000; }`,
		"own-tritanopia": `gitea-theme-meta-info {
	--theme-display-name: "Own";
	--theme-colorblind-type: "blue-yellow";
}`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "theme-"+name+".css"), []byte(css), 0o600))
	}
	defer webtheme.ResetForTesting() // last, when the paths are back
	defer test.MockVariableValue(&setting.CustomPath, custom)()
	defer test.MockVariableValue(&setting.UI.Themes, nil)()
	webtheme.ResetForTesting()

	session := loginUser(t, "user2")
	page := func() (*HTMLDoc, string) {
		resp := session.MakeRequest(t, NewRequest(t, http.MethodGet, "/user/settings/appearance"), http.StatusOK)
		body := resp.Body.String()
		return NewHTMLParser(t, strings.NewReader(body)), body
	}
	radio := func(doc *HTMLDoc, in, value string) *goquery.Selection {
		return doc.Find(in + ` input[type="radio"][name="theme"]`).FilterFunction(func(_ int, s *goquery.Selection) bool {
			return s.AttrOr("value", "") == value
		})
	}
	card := func(doc *HTMLDoc, value string) *goquery.Selection {
		c := radio(doc, ".theme-cards", value).Closest("label.theme-card")
		require.Equal(t, 1, c.Length(), value)
		return c
	}
	text := func(s *goquery.Selection) string { return strings.TrimSpace(s.Text()) }

	doc, body := page()
	assert.Equal(t, 1, doc.Find(`[role="radiogroup"][aria-label="Theme"]`).Length())

	own := card(doc, "own")
	assert.Equal(t, "Own", text(own.Find(".theme-card-name")))
	assert.Equal(t, "black and green", text(own.Find(".theme-card-desc")))
	assert.Equal(t, "--theme-preview-bg: #030303; --theme-preview-line: #25521c; --theme-preview-text: #88dc6c; --theme-preview-accent: #88dc6c;",
		own.Find(".theme-card-preview").AttrOr("style", ""))
	assert.False(t, own.Find(".theme-card-preview").HasClass("split"))

	halves := card(doc, "own-halves").Find(".theme-card-preview")
	assert.True(t, halves.HasClass("split"))
	assert.Contains(t, halves.AttrOr("style", ""), "--theme-preview-bg-light: #ffffff;")

	hostile := card(doc, "hostile")
	_, styled := hostile.Find(".theme-card-preview").Attr("style")
	assert.False(t, styled, "the plain preview")
	assert.Equal(t, "<script>alert(1)</script>", text(hostile.Find(".theme-card-name")))
	assert.Equal(t, `"><img src=x onerror=alert(2)>`, text(hostile.Find(".theme-card-desc")))
	assert.Zero(t, doc.Find("img[onerror], [onmouseover]").Length())
	for _, raw := range []string{"<script>alert(1)", "<img src=x", "evil.example", "expression(", "alert(4)"} {
		assert.NotContains(t, body, raw)
	}

	oddCard := card(doc, odd)
	_, styled = oddCard.Find(".theme-card-preview").Attr("style")
	assert.False(t, styled, "the plain preview")
	assert.Equal(t, odd, text(oddCard.Find(".theme-card-name")))

	assert.Zero(t, radio(doc, ".theme-cards", "own-tritanopia").Length())
	blind := radio(doc, ".theme-colorblind-list", "own-tritanopia")
	require.Equal(t, 1, blind.Length())
	assert.Contains(t, text(blind.Closest("label")), "Blue-yellow colorblind friendly")

	session.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, "/user/settings/appearance/theme", map[string]string{"theme": odd}), http.StatusSeeOther)
	doc, _ = page()
	assert.Equal(t, odd, doc.Find("html").AttrOr("data-theme", ""))
	checked := doc.Find(`input[type="radio"][name="theme"][checked]`)
	require.Equal(t, 1, checked.Length())
	assert.Equal(t, odd, checked.AttrOr("value", ""))

	defer test.MockVariableValue(&setting.UI.Themes, []string{"own", "own-tritanopia"})()
	webtheme.ResetForTesting()
	doc, _ = page()
	values := func(in string) []string {
		return doc.Find(in + ` input[name="theme"]`).Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("value", "") })
	}
	assert.Equal(t, []string{"own"}, values(".theme-cards"))
	assert.Equal(t, []string{"own-tritanopia"}, values(".theme-colorblind-list"))
}
