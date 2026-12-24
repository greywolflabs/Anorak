// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAntigravitySettings(t *testing.T) {
	var s map[string]string
	require.NoError(t, json.Unmarshal(AntigravitySettings(), &s))
	assert.Equal(t, map[string]string{"toolPermission": "request-review", "agentMode": ""}, s)
}

func TestAntigravityAgent(t *testing.T) {
	node, err := AntigravityAgent("anorak-0123456789abcdef", true)
	require.NoError(t, err)
	assert.Contains(t, string(node), "\nname: anorak-0123456789abcdef\ndescription: An Anorak turn\ntools: []\n")
	plan, err := AntigravityAgent("anorak-0123456789abcdef", false)
	require.NoError(t, err)
	assert.Contains(t, string(plan), "\ntools:\n  - read_file\nmainAgent: true\nsubagent: false\n---\n")
	_, err = AntigravityAgent("anorak-node\ntools: [run_command]", true)
	assert.Error(t, err)
}

func TestAntigravitySignsOut(t *testing.T) {
	e, ok := EngineByName(EngineAntigravity)
	require.True(t, ok)
	assert.True(t, e.Signs(EngineLogout), "with the protocol's logout")
	assert.Nil(t, e.SignArgs(EngineLogout))
	assert.Equal(t, []string{"acp", "--login"}, e.SignArgs(EngineLogin))
}

// TestEnginePin checks hosts install the release, from the URLs, tools/install.sh installs and checks.
func TestEnginePin(t *testing.T) {
	script, err := os.ReadFile("../../../tools/install.sh")
	require.NoError(t, err)
	version := regexp.MustCompile(`(?m)^antigravity_version=(\S+)`).FindSubmatch(script)
	base := regexp.MustCompile(`(?m)^antigravity_url=(\S+)`).FindSubmatch(script)
	require.NotNil(t, version)
	require.NotNil(t, base)
	pin, ok := EnginePin(EngineAntigravity)
	require.True(t, ok)
	assert.Equal(t, string(version[1]), pin.Version)
	assert.Equal(t, antigravityURL, strings.ReplaceAll(string(base[1]), "$antigravity_version", pin.Version)+"/")
	files := map[string]string{"darwin-arm64": "darwin-aarch64", "linux-x86_64": "linux-x86_64", "linux-aarch64 | linux-arm64": "linux-aarch64"}
	for _, m := range regexp.MustCompile(`(?m)^\s+(darwin-arm64|linux-x86_64|linux-aarch64 \| linux-arm64)\) file=(\S+) sum=[0-9a-f]{128}`).FindAllSubmatch(script, -1) {
		d, ok := pin.Downloads[files[string(m[1])]]
		require.True(t, ok, string(m[1]))
		assert.Equal(t, antigravityURL+string(m[2]), d.URL)
		assert.Regexp(t, `^[0-9a-f]{64}$`, d.SHA256)
		assert.Equal(t, "antigravity", d.Cmd, "the one file the script takes from the archive")
		delete(files, string(m[1]))
	}
	assert.Empty(t, files, "every kind of machine the script installs on")
	assert.Len(t, pin.Downloads, 3)
	assert.True(t, IsEnginePin(pin))
	pin.Revision = 7
	assert.True(t, IsEnginePin(pin), "at any revision")
	pin.Version = "9.9.9"
	assert.False(t, IsEnginePin(pin))
	_, ok = EnginePin(EngineGemini)
	assert.False(t, ok)
}
