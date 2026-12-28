// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package misc

import (
	"testing"

	"gitea.dev/services/webtheme"

	"github.com/stretchr/testify/assert"
)

func TestManifestColors(t *testing.T) {
	background, navColor, icon := manifestColors(&webtheme.ThemeMetaInfo{ColorScheme: "dark"})
	assert.Equal(t, []string{"#101117", "#101117", "logo-maskable-dark.png"}, []string{background, navColor, icon})
	background, navColor, icon = manifestColors(&webtheme.ThemeMetaInfo{})
	assert.Equal(t, []string{"#ffffff", "#f6f7fa", "logo-maskable.png"}, []string{background, navColor, icon})
	background, navColor, icon = manifestColors(&webtheme.ThemeMetaInfo{ColorScheme: "dark", BrowserColor: "#000000"})
	assert.Equal(t, []string{"#000000", "#000000", "logo-maskable-dark.png"}, []string{background, navColor, icon})
}
