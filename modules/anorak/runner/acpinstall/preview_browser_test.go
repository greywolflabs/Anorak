// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acpinstall

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The agent host image and the install script carry the preview browser the host checks against PreviewBrowser, so
// they pin the same version, sums and libraries.
func TestPreviewBrowserPinsAgree(t *testing.T) {
	image, err := os.ReadFile("../../../../docker/agent-host/Containerfile")
	require.NoError(t, err)
	script, err := os.ReadFile("../../../../tools/install.sh")
	require.NoError(t, err)

	assert.Contains(t, string(image), "ARG PREVIEW_BROWSER_VERSION="+PreviewBrowser.Version+"\n")
	assert.Contains(t, previewBrowserURL, "/"+PreviewBrowser.Version+"/")
	for arch, platform := range map[string]string{"amd64": "linux-x86_64", "arm64": "linux-aarch64"} {
		f := PreviewBrowser.Files[platform]
		assert.Contains(t, string(image), arch+") platform="+strings.TrimPrefix(f.Dir, "chrome-headless-shell-")+" sum="+f.SHA256+" ;;")
	}

	words := func(re string, b []byte) []string {
		m := regexp.MustCompile(re).FindSubmatch(b)
		require.NotNil(t, m, re)
		return strings.Fields(strings.NewReplacer("\\", " ", "\n", " ").Replace(string(m[1])))
	}
	assert.Equal(t, agent.PreviewBrowserPackages, words(`(?s)--no-install-recommends \\\n\s+(libasound2.*?fonts-liberation)`, image))
	assert.Equal(t, agent.PreviewBrowserPackages, words(`(?s)preview_browser_packages=\((.*?)\)`, script))
}
