// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent_test

import (
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseMCPConfig: the servers by the names the file gives them, and a digest that only their definitions change.
func TestParseMCPConfig(t *testing.T) {
	a, err := agent.ParseMCPConfig([]byte(`{"mcpServers":{"web search":{"command":"x","args":["1"]},"a.b":{"url":"https://h"}}}`))
	require.NoError(t, err)
	assert.Equal(t, []string{"a.b", "web search"}, a.Servers)
	b, err := agent.ParseMCPConfig([]byte("{\n  \"mcpServers\": {\"a.b\": {\"url\": \"https://h\"}, \"web search\": {\"args\": [\"1\"], \"command\": \"x\"}}\n}"))
	require.NoError(t, err)
	assert.Equal(t, a.Digest, b.Digest, "the same servers, laid out otherwise")
	c, err := agent.ParseMCPConfig([]byte(`{"mcpServers":{"web search":{"command":"y","args":["1"]},"a.b":{"url":"https://h"}}}`))
	require.NoError(t, err)
	assert.NotEqual(t, a.Digest, c.Digest, "a changed command")
	for _, none := range []string{`{}`, `{"mcpServers":null}`} {
		m, err := agent.ParseMCPConfig([]byte(none))
		require.NoError(t, err, none)
		assert.Empty(t, m.Servers, none)
	}
	for _, bad := range []string{`{"mcpServers":[]}`, `{"mcpServers":"x"}`} {
		_, err = agent.ParseMCPConfig([]byte(bad))
		require.Error(t, err, bad)
	}
	_, err = agent.ParseMCPConfig([]byte("{"))
	require.Error(t, err)
	_, err = agent.ParseMCPConfig([]byte(`{"mcpServers":{"x":"` + strings.Repeat("a", agent.MaxMCPConfigBytes) + `"}}`))
	require.Error(t, err)
}
