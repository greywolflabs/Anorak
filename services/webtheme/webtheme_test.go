// Copyright 2024 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package webtheme

import (
	"os"
	"regexp"
	"testing"

	"gitea.dev/modules/container"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseThemeMetaInfo(t *testing.T) {
	m := parseThemeMetaInfoToMap(`gitea-theme-meta-info {
	--k1: "v1";
	--k2: "v\"2";
	--k3: 'v3';
	--k4: 'v\'4';
	--k5: v5;
}`)
	assert.Equal(t, map[string]string{
		"--k1": "v1",
		"--k2": `v"2`,
		"--k3": "v3",
		"--k4": "v'4",
		"--k5": "v5",
	}, m)

	// if an auto theme imports others, the meta info should be extracted from the last one
	// the meta in imported themes should be ignored to avoid incorrect overriding
	m = parseThemeMetaInfoToMap(`
@media (prefers-color-scheme: dark) { gitea-theme-meta-info { --k1: foo; } }
@media (prefers-color-scheme: light) { gitea-theme-meta-info { --k1: bar; } }
gitea-theme-meta-info {
	--k2: real;
}`)
	assert.Equal(t, map[string]string{"--k2": "real"}, m)

	// compressed CSS, no trailing semicolon
	m = parseThemeMetaInfoToMap(`gitea-theme-meta-info{--k1:"v1"}`)
	assert.Equal(t, map[string]string{"--k1": "v1"}, m)
	m = parseThemeMetaInfoToMap(`gitea-theme-meta-info{--k1:"v1";--k2:"v2"}`)
	assert.Equal(t, map[string]string{"--k1": "v1", "--k2": "v2"}, m)
}

func TestBrowserColors(t *testing.T) {
	assert.Equal(t, []BrowserColor{{Color: NavColorLight}}, (&ThemeMetaInfo{ColorScheme: "light"}).BrowserColors())
	assert.Equal(t, []BrowserColor{{Color: NavColorDark}}, (&ThemeMetaInfo{ColorScheme: "dark"}).BrowserColors())
	both := []BrowserColor{
		{Color: NavColorLight, Media: "(prefers-color-scheme: light)"},
		{Color: NavColorDark, Media: "(prefers-color-scheme: dark)"},
	}
	assert.Equal(t, both, (&ThemeMetaInfo{ColorScheme: "auto"}).BrowserColors())
	assert.Equal(t, both, (&ThemeMetaInfo{}).BrowserColors()) // a custom theme without the meta info

	own := parseThemeMetaInfo("theme-own.css", `gitea-theme-meta-info { --theme-color-scheme: "dark"; --theme-browser-color: #1F1e1d; }`)
	assert.Equal(t, []BrowserColor{{Color: "#1F1e1d"}}, own.BrowserColors())
	for _, notPlain := range []string{"red", "#12", "#1234567", "rgb(0, 0, 0)", `"#000\"><script>"`, "#000 url(x)"} {
		info := parseThemeMetaInfo("theme-own.css", `gitea-theme-meta-info { --theme-color-scheme: "dark"; --theme-browser-color: `+notPlain+`; }`)
		assert.Equal(t, []BrowserColor{{Color: NavColorDark}}, info.BrowserColors(), notPlain)
	}
}

func TestAnorakThemes(t *testing.T) {
	defer test.MockVariableValue(&setting.StaticRootPath, "../..")()
	defer test.MockVariableValue(&setting.UI.Themes, []string{"anorak-terminal", "anorak-mono", "anorak-ember"})()
	themeList, themeMap := loadThemesFromAssets(true)
	require.Len(t, themeList, 3) // THEMES limits the list to them

	reVar := regexp.MustCompile(`(?m)^\s*(--color-[-\w]+):\s*([^;]+);`)
	variables := func(path string) map[string]string {
		content, err := os.ReadFile("../../web_src/css/" + path)
		require.NoError(t, err)
		m := map[string]string{}
		for _, match := range reVar.FindAllStringSubmatch(string(content), -1) {
			m[match[1]] = match[2]
		}
		return m
	}
	needed := container.Set[string]{} // what Dark's file sets, and Anorak's own colors
	for _, path := range []string{"themes/theme-gitea-dark.css", "modules/theme-defaults.css"} {
		for name := range variables(path) {
			needed.Add(name)
		}
	}
	require.Contains(t, needed, "--color-anorak-accent")
	for name, displayName := range map[string]string{"anorak-terminal": "Terminal", "anorak-mono": "Mono", "anorak-ember": "Ember"} {
		info := themeMap[name]
		require.NotNil(t, info, name)
		assert.Equal(t, displayName, info.DisplayName)
		assert.Equal(t, "dark", info.ColorScheme)
		vars := variables("themes/theme-" + name + ".css")
		assert.Equal(t, vars["--color-nav-bg"], info.BrowserColor, name)
		for neededName := range needed {
			assert.Contains(t, vars, neededName, "%s must set every variable Dark and theme-defaults.css set", name)
		}
	}
}
