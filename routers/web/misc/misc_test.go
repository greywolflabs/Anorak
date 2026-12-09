// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package misc

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestManifestColors(t *testing.T) {
	background, navColor, icon := manifestColors("dark")
	assert.Equal(t, []string{"#101117", "#101117", "logo-maskable-dark.png"}, []string{background, navColor, icon})
	background, navColor, icon = manifestColors("")
	assert.Equal(t, []string{"#ffffff", "#f6f7fa", "logo-maskable.png"}, []string{background, navColor, icon})
}
