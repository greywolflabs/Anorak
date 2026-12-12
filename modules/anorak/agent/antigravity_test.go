// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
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
