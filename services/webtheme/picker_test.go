// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package webtheme

import (
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
)

func TestParseThemePreview(t *testing.T) {
	info := parseThemeMetaInfo("theme-own.css", `gitea-theme-meta-info {
	--theme-display-name: "Own";
	--theme-description: "black and green";
	--theme-preview-bg: "#030303";
	--theme-preview-line: #25521c;
	--theme-preview-text: "#8d6";
	--theme-preview-accent: "#88DC6C";
}`)
	assert.Equal(t, "black and green", info.GetDescription())
	assert.Equal(t, &ThemePreview{Bg: "#030303", Line: "#25521c", Text: "#8d6", Accent: "#88DC6C"}, info.Preview)

	good := map[string]string{
		"--theme-preview-bg":     "#14151b",
		"--theme-preview-line":   "#353748",
		"--theme-preview-text":   "#e6e6ef",
		"--theme-preview-accent": "#925beb",
	}
	with := func(key, value string) map[string]string {
		m := map[string]string{key: value}
		for k, v := range good {
			if k != key {
				m[k] = v
			}
		}
		return m
	}
	assert.Equal(t, "#ffffff", parseThemePreview(with("--theme-preview-bg-light", "#ffffff")).BgLight)

	// anything but a plain hex color gives the plain preview: the values go into a style attribute
	assert.Nil(t, parseThemePreview(nil))
	assert.Nil(t, parseThemePreview(map[string]string{"--theme-preview-bg": "#14151b"}))
	for _, bad := range []string{
		"", "red", "#12345", "#1234567", "#14151b80", "14151b", "#14151g", " #14151b", "#14151b ", "#14151b\n",
		"#fff;background:url(//evil.example/x)", "url(javascript:alert(1))", "expression(alert(1))", "var(--color-primary)",
		`#fff"><script>alert(1)</script>`, "rgb(0,0,0)", "#fff}body{display:none",
	} {
		for key := range good {
			assert.Nil(t, parseThemePreview(with(key, bad)), "%s: %q", key, bad)
		}
		assert.Nil(t, parseThemePreview(with("--theme-preview-bg-light", bad)), "bg-light: %q", bad)
	}

	// a meta block without a display name keeps the file's name
	assert.Equal(t, "own", parseThemeMetaInfo("theme-own.css", `gitea-theme-meta-info { --theme-color-scheme: "dark"; }`).DisplayName)
	// a block that can't be read gives the name alone
	info = parseThemeMetaInfo("theme-own.css", `gitea-theme-meta-info { --theme-preview-bg: "#030303" --theme-preview-line }`)
	assert.Equal(t, "own", info.DisplayName)
	assert.Nil(t, info.Preview)
}

// whole theme files, as an admin may write them, through the collector: a block the parser can't read gives the
// file's name and the plain preview, never a half-read one
func TestCollectThemeFilesPreview(t *testing.T) {
	themes, err := collectThemeFiles(fstest.MapFS{
		"css/theme-quoted.css": {Data: []byte(`gitea-theme-meta-info{--theme-display-name:"Quoted";--theme-preview-bg:"#030303";--theme-preview-line:"#25521c";--theme-preview-text:"#88dc6c";--theme-preview-accent:"#88dc6c"}:root{--color-body:#030303}`)},
		"css/theme-bare.css":   {Data: []byte("gitea-theme-meta-info {\n  --theme-display-name: Bare;\n  --theme-preview-bg: #fff;\n  --theme-preview-line: #d0d7de;\n  --theme-preview-text: #30363b;\n  --theme-preview-accent: #925beb;\n}\n")},
		// minified, the last value bare and more rules after it: the value ends at the block's brace
		"css/theme-minified.css": {Data: []byte(`gitea-theme-meta-info{--theme-display-name:"Minified";--theme-preview-bg:#030303;--theme-preview-line:#25521c;--theme-preview-text:#88dc6c;--theme-preview-accent:#88dc6c}:root{--is-dark-theme:true;--color-primary:#4183c4}.a{color:red}`)},
		// the docs' example (docs/site/src/content/docs/themes.md), with its comments; then spaces around a bare value and no last semicolon
		"css/theme-harbor.css": {Data: []byte(`/* Harbor */
gitea-theme-meta-info {
  --theme-display-name: "Harbor";
  --theme-description: "blue and sand"; /* the small line under the name */
  --theme-preview-bg: "#0f1b2d"; /* the page */
  --theme-preview-line: "#2c4160"; /* lines */
  --theme-preview-text: "#e8e2d0"; /* words */
  --theme-preview-accent: "#e0b973"; /* buttons and links */
}
:root { --color-body: #0f1b2d; }`)},
		"css/theme-spaced.css": {Data: []byte("gitea-theme-meta-info {\n  /* a note; with a semicolon */\n  --theme-preview-bg:  #fff ;\n  --theme-preview-line: #d0d7de ;\n  --theme-preview-text: #30363b;\n  --theme-preview-accent: #925beb\n}\n")},
		"css/theme-bare-hostile.css": {Data: []byte(`gitea-theme-meta-info {
	--theme-display-name: "Hostile";
	--theme-colorblind-type: "red-green";
	--theme-preview-bg: #fff;background:url(//evil.example/x);
	--theme-preview-line: #fff;
	--theme-preview-text: #fff;
	--theme-preview-accent: #fff;
}`)},
		"css/theme-quoted-hostile.css": {Data: []byte(`gitea-theme-meta-info {
	--theme-display-name: "Quoted hostile";
	--theme-preview-bg: "#fff;background:url(//evil.example/x)";
	--theme-preview-line: "#fff";
	--theme-preview-text: "#fff";
	--theme-preview-accent: '#fff" onmouseover="alert(1)';
}`)},
		"css/theme-unclosed.css": {Data: []byte(`gitea-theme-meta-info { --theme-display-name: "Unclosed; --theme-preview-bg: #fff;`)},
		"css/theme-none.css":     {Data: []byte(`:root { --color-body: #000; }`)},
		"css/index.css":          {Data: []byte(`gitea-theme-meta-info { --theme-display-name: "Not a theme"; }`)},
	}, "css")
	assert.NoError(t, err)
	got := map[string]*ThemeMetaInfo{}
	for _, theme := range themes {
		got[theme.InternalName] = theme
	}
	assert.Len(t, got, 9)
	assert.Equal(t, "blue and sand", got["harbor"].Description)
	assert.Equal(t, &ThemePreview{Bg: "#0f1b2d", Line: "#2c4160", Text: "#e8e2d0", Accent: "#e0b973"}, got["harbor"].Preview)
	assert.Equal(t, &ThemePreview{Bg: "#fff", Line: "#d0d7de", Text: "#30363b", Accent: "#925beb"}, got["spaced"].Preview)
	assert.Equal(t, "Minified", got["minified"].DisplayName)
	assert.Equal(t, &ThemePreview{Bg: "#030303", Line: "#25521c", Text: "#88dc6c", Accent: "#88dc6c"}, got["minified"].Preview)
	assert.Equal(t, "Quoted", got["quoted"].DisplayName)
	assert.Equal(t, &ThemePreview{Bg: "#030303", Line: "#25521c", Text: "#88dc6c", Accent: "#88dc6c"}, got["quoted"].Preview)
	assert.Equal(t, "Bare", got["bare"].DisplayName)
	assert.Equal(t, &ThemePreview{Bg: "#fff", Line: "#d0d7de", Text: "#30363b", Accent: "#925beb"}, got["bare"].Preview)
	assert.Equal(t, "Quoted hostile", got["quoted-hostile"].DisplayName)
	assert.Nil(t, got["quoted-hostile"].Preview)
	for _, name := range []string{"bare-hostile", "unclosed", "none"} {
		assert.Equal(t, &ThemeMetaInfo{FileName: "theme-" + name + ".css", InternalName: name, DisplayName: name}, got[name])
	}
}

func TestSplitPickerThemes(t *testing.T) {
	theme := func(internal, display, colorblind string) *ThemeMetaInfo {
		return &ThemeMetaInfo{InternalName: internal, DisplayName: display, ColorblindType: colorblind}
	}
	names := func(themes []*ThemeMetaInfo) (ret []string) {
		for _, theme := range themes {
			ret = append(ret, theme.InternalName)
		}
		return ret
	}
	cards, colorblind := splitPickerThemes([]*ThemeMetaInfo{ // as GetAvailableThemes orders them: the default first, then by type and name
		theme("gitea-dark", "Dark", ""),
		theme("gitea-auto", "Auto", ""),
		theme("anorak-ember", "Ember", ""),
		theme("gitea-light", "Light", ""),
		theme("anorak-mono", "Mono", ""),
		theme("zebra", "zebra", ""),
		theme("own", "Aardvark", ""),
		theme("anorak-terminal", "Terminal", ""),
		theme("own-tritanopia", "Aardvark", "blue-yellow"),
		theme("gitea-auto-tritanopia", "Auto", "blue-yellow"),
		theme("gitea-dark-tritanopia", "Dark", "blue-yellow"),
		theme("gitea-light-tritanopia", "Light", "blue-yellow"),
		theme("gitea-auto-protanopia-deuteranopia", "Auto", "red-green"),
		theme("gitea-dark-protanopia-deuteranopia", "Dark", "red-green"),
		theme("gitea-light-protanopia-deuteranopia", "Light", "red-green"),
	})
	assert.Equal(t, []string{"gitea-auto", "gitea-light", "gitea-dark", "anorak-terminal", "anorak-mono", "anorak-ember", "own", "zebra"}, names(cards))
	assert.Equal(t, []string{
		"gitea-auto-protanopia-deuteranopia", "gitea-auto-tritanopia",
		"gitea-light-protanopia-deuteranopia", "gitea-light-tritanopia",
		"gitea-dark-protanopia-deuteranopia", "gitea-dark-tritanopia",
		"own-tritanopia",
	}, names(colorblind))

	cards, colorblind = splitPickerThemes(nil)
	assert.Empty(t, cards)
	assert.Empty(t, colorblind)
}
