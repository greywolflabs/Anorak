// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsMCPServerPath(t *testing.T) {
	for p, want := range map[string]bool{
		"mcp/slack.yaml": true, "mcp/my-jira2.yaml": true,
		"mcp/Slack.yaml": false, "mcp/slack.yml": false, "mcp/a/b.yaml": false, "mcp/.yaml": false, "slack.yaml": false, "nodes/slack.yaml": false,
	} {
		assert.Equal(t, want, IsMCPServerPath(p), p)
	}
}

func TestNewMCPServer(t *testing.T) {
	content, err := NewMCPServer("https://mcp.example.com/slack/mcp", "Team Slack", "SLACK_BOT_TOKEN")
	require.NoError(t, err)
	want, err := readTestdata("mcp/slack.yaml")
	require.NoError(t, err)
	assert.Equal(t, string(want), string(content), "the docs' example, written by the form")
	s, err := ParseMCPServer("mcp/slack.yaml", content)
	require.NoError(t, err)
	assert.Equal(t, "Team Slack", s.Description)

	content, err = NewMCPServer("http://10.0.0.5:8080/mcp", "", "")
	require.NoError(t, err)
	assert.Equal(t, "url: http://10.0.0.5:8080/mcp\n", string(content), "no secret, no headers")
	_, err = NewMCPServer("https://x", "", "SLACK TOKEN")
	assert.ErrorContains(t, err, "isn't a secret name")
}

func TestMCPHeaderRows(t *testing.T) {
	for value, want := range map[string][3]any{
		"ops":                               {"ops", "", true},
		"Bearer ${{ secrets.T }}":           {"Bearer", "T", true},
		"${{secrets.T}}":                    {"", "T", true},
		"token=${{ secrets.T }}":            {"", "", false},
		"${{ secrets.A }}:${{ secrets.B }}": {"", "", false},
		"${{ secrets.T }} trailing":         {"", "", false},
	} {
		text, secret, ok := SplitMCPHeader(value)
		assert.Equal(t, want, [3]any{text, secret, ok}, value)
		if ok {
			t2, s2, _ := SplitMCPHeader(MCPHeaderValue(text, secret))
			assert.Equal(t, [2]string{text, secret}, [2]string{t2, s2}, "a row writes its value back")
		}
	}
}

func TestMCPServerEdits(t *testing.T) {
	src := "# Slack for the team\nurl: https://mcp.example.com/slack/mcp # the gateway\nheaders:\n  # the bot's token\n  Authorization: Bearer ${{ secrets.SLACK_BOT_TOKEN }}\n  X-Sig: ${{ secrets.A }}:${{ secrets.B }}\n"
	out, err := SetMCPServerField([]byte(src), "description", "Team Slack")
	require.NoError(t, err)
	assert.Equal(t, "# Slack for the team\nurl: https://mcp.example.com/slack/mcp # the gateway\ndescription: Team Slack\nheaders:\n  # the bot's token\n  Authorization: Bearer ${{ secrets.SLACK_BOT_TOKEN }}\n  X-Sig: ${{ secrets.A }}:${{ secrets.B }}\n", string(out))
	out, err = SetMCPHeader(out, "authorization", MCPHeaderValue("Bearer", "SLACK_TOKEN"))
	require.NoError(t, err)
	assert.Contains(t, string(out), "  # the bot's token\n  Authorization: Bearer ${{ secrets.SLACK_TOKEN }}\n", "the header as written, matched without case")
	out, err = SetMCPHeader(out, "X-Team", "ops")
	require.NoError(t, err)
	out, err = RenameMCPHeader(out, "X-Team", "X-Group")
	require.NoError(t, err)
	_, err = RenameMCPHeader(out, "X-Group", "authorization")
	assert.ErrorContains(t, err, "a header Authorization already exists")
	out, err = RemoveMCPHeader(out, "Authorization")
	require.NoError(t, err)
	assert.Equal(t, "# Slack for the team\nurl: https://mcp.example.com/slack/mcp # the gateway\ndescription: Team Slack\nheaders:\n  X-Sig: ${{ secrets.A }}:${{ secrets.B }}\n  X-Group: ops\n", string(out), "the row the form can't show stays as written")
	s, err := ParseMCPServer("mcp/slack.yaml", out)
	require.NoError(t, err)
	assert.Len(t, s.Headers, 2)
	out, err = RemoveMCPHeader(out, "X-Sig")
	require.NoError(t, err)
	out, err = RemoveMCPHeader(out, "X-Group")
	require.NoError(t, err)
	assert.Equal(t, "# Slack for the team\nurl: https://mcp.example.com/slack/mcp # the gateway\ndescription: Team Slack\n", string(out), "the last header takes headers: along")
	out, err = SetMCPServerField(out, "description", "")
	require.NoError(t, err)
	out, err = SetMCPHeader(out, "X-Team", "ops")
	require.NoError(t, err)
	assert.Equal(t, "# Slack for the team\nurl: https://mcp.example.com/slack/mcp # the gateway\nheaders:\n  X-Team: ops\n", string(out))

	flow, err := SetMCPHeader([]byte("url: http://x\nheaders: {X-Team: ops}\n"), "X-Env", "dev")
	require.NoError(t, err)
	assert.Equal(t, "url: http://x\nheaders: {X-Team: ops, X-Env: dev}\n", string(flow))
	flow, err = RemoveMCPHeader(flow, "x-team")
	require.NoError(t, err)
	assert.Equal(t, "url: http://x\nheaders: {X-Env: dev}\n", string(flow))
	_, err = SetMCPHeader(flow, "X Env", "dev")
	assert.ErrorContains(t, err, "isn't a header name")
}

func TestRenameMCPServerIn(t *testing.T) {
	assert.Equal(t, "read_issue, team.search,team.post , jira.x", RenameMCPServerIn("read_issue, slack.search,slack.post , jira.x", "slack", "team"))
	assert.Equal(t, []string{"slack", "jira"}, MCPServersIn("read_issue, slack.search, jira.x, ${{ inputs.more }}"))
}

func TestMCPProgramEdits(t *testing.T) {
	out, err := RemoveMCPServerKey([]byte("url: https://x\ndescription: GitHub\nheaders:\n  X-A: b\n"), "url")
	require.NoError(t, err)
	out, err = RemoveMCPServerKey(out, "headers")
	require.NoError(t, err)
	out, err = SetMCPServerField(out, "command", "npx")
	require.NoError(t, err)
	out, err = SetMCPArgs(out, []string{"-y", "@modelcontextprotocol/server-github@2025.4.8"})
	require.NoError(t, err)
	out, err = SetMCPEnv(out, "GITHUB_PERSONAL_ACCESS_TOKEN", MCPHeaderValue("", "GH_MCP"))
	require.NoError(t, err)
	out, err = SetMCPEnv(out, "DEBUG", "0")
	require.NoError(t, err)
	assert.Equal(t, "command: npx\nargs: [-y, '@modelcontextprotocol/server-github@2025.4.8']\ndescription: GitHub\nenv:\n  GITHUB_PERSONAL_ACCESS_TOKEN: ${{ secrets.GH_MCP }}\n  DEBUG: 0\n", string(out))
	s, err := ParseMCPServer("mcp/github.yaml", out)
	require.NoError(t, err)
	assert.Equal(t, []string{"-y", "@modelcontextprotocol/server-github@2025.4.8"}, s.Args)

	out, err = SetMCPArgs(out, []string{"server.js"})
	require.NoError(t, err)
	assert.Contains(t, string(out), "args: [server.js]\n")
	out, err = RenameMCPEnv(out, "DEBUG", "LOG_LEVEL")
	require.NoError(t, err)
	_, err = RenameMCPEnv(out, "LOG_LEVEL", "GITHUB_PERSONAL_ACCESS_TOKEN")
	assert.ErrorContains(t, err, "a variable GITHUB_PERSONAL_ACCESS_TOKEN already exists")
	_, err = SetMCPEnv(out, "1X", "a")
	assert.ErrorContains(t, err, "isn't a variable name")
	out, err = RemoveMCPEnv(out, "LOG_LEVEL")
	require.NoError(t, err)
	out, err = RemoveMCPEnv(out, "GITHUB_PERSONAL_ACCESS_TOKEN")
	require.NoError(t, err)
	out, err = SetMCPArgs(out, nil)
	require.NoError(t, err)
	assert.Equal(t, "command: npx\ndescription: GitHub\n", string(out), "the last variable takes env: along, no args removes args:")
}
