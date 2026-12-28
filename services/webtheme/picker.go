// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package webtheme

import (
	"regexp"
	"slices"
	"strings"
)

// ThemePreview holds the colors of a theme's card in the picker, each a plain hex color
type ThemePreview struct {
	Bg      string
	BgLight string // optional: the card shows the two backgrounds side by side, as for a theme that follows the device
	Line    string
	Text    string
	Accent  string
}

var plainHexColor = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)

// parseThemePreview returns nil unless every color is a plain hex one: the values come from a theme file and go into a style attribute
func parseThemePreview(m map[string]string) *ThemePreview {
	preview := &ThemePreview{
		Bg:      m["--theme-preview-bg"],
		BgLight: m["--theme-preview-bg-light"],
		Line:    m["--theme-preview-line"],
		Text:    m["--theme-preview-text"],
		Accent:  m["--theme-preview-accent"],
	}
	for _, color := range []string{preview.Bg, preview.Line, preview.Text, preview.Accent} {
		if !plainHexColor.MatchString(color) {
			return nil
		}
	}
	if _, given := m["--theme-preview-bg-light"]; given && !plainHexColor.MatchString(preview.BgLight) {
		return nil
	}
	return preview
}

// the picker's order for the bundled themes; any other theme follows by its display name
var pickerOrder = []string{
	"gitea-auto",
	"gitea-light",
	"gitea-dark",
	"anorak-terminal",
	"anorak-mono",
	"anorak-ember",
	"gitea-auto-protanopia-deuteranopia",
	"gitea-auto-tritanopia",
	"gitea-light-protanopia-deuteranopia",
	"gitea-light-tritanopia",
	"gitea-dark-protanopia-deuteranopia",
	"gitea-dark-tritanopia",
}

func pickerRank(info *ThemeMetaInfo) int {
	if i := slices.Index(pickerOrder, info.InternalName); i >= 0 {
		return i
	}
	return len(pickerOrder)
}

func splitPickerThemes(themes []*ThemeMetaInfo) (cards, colorblind []*ThemeMetaInfo) {
	sorted := slices.Clone(themes)
	slices.SortStableFunc(sorted, func(a, b *ThemeMetaInfo) int {
		if ra, rb := pickerRank(a), pickerRank(b); ra != rb {
			return ra - rb
		}
		return strings.Compare(strings.ToLower(a.DisplayName), strings.ToLower(b.DisplayName))
	})
	for _, theme := range sorted {
		if theme.ColorblindType == "" {
			cards = append(cards, theme)
		} else {
			colorblind = append(colorblind, theme)
		}
	}
	return cards, colorblind
}

// PickerThemes returns the available themes for the settings page: those drawn as cards, and the colorblind versions listed under them
func PickerThemes() (cards, colorblind []*ThemeMetaInfo) {
	return splitPickerThemes(GetAvailableThemes())
}

// ResetForTesting drops the loaded themes, so a test's own theme files are found
func ResetForTesting() {
	themeCollection.Store(nil)
}
