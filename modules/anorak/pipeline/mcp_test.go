// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pipeline

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseMCPServer(t *testing.T) {
	content, err := readTestdata("mcp/slack.yaml")
	require.NoError(t, err)
	s, err := ParseMCPServer("mcp/slack.yaml", content)
	require.NoError(t, err)
	assert.Equal(t, &MCPServer{Name: "slack", URL: "https://mcp.example.com/slack/mcp", Description: "Team Slack", Headers: []MCPHeader{{"Authorization", "Bearer ${{ secrets.SLACK_BOT_TOKEN }}"}}}, s)
	assert.Equal(t, []string{"SLACK_BOT_TOKEN"}, MCPSecrets(s.Headers[0].Value))
	assert.Equal(t, "Bearer xoxb-1", FillMCPHeader(s.Headers[0].Value, func(string) string { return "xoxb-1" }))

	_, err = ParseMCPServer("mcp/local.yaml", []byte("url: http://10.0.0.5:8080/mcp\nheaders: {X-Team: ops}\n"))
	require.NoError(t, err, "plain http without secrets")

	for src, msg := range map[string]string{
		"description: x\n":                    "url or command is required",
		"url: ftp://x\n":                      "url must be an http or https address",
		"url: https://u:p@x/mcp\n":            "url can't hold a user or password",
		"url: https://${{ vars.HOST }}/mcp\n": "url must be written out",
		"url: https://x\ncolour: red\n":       "colour isn't a server file key",
		"url: https://x\nheaders: [a]\n":      "headers must be a mapping",
		"url: http://x\nheaders:\n  Authorization: Bearer ${{ secrets.T }}\n":             "headers.Authorization uses a secret, so url must be https",
		"url: https://x\nheaders:\n  Authorization: Bearer ${{ secrets.GITHUB_TOKEN }}\n": "headers.Authorization can't use GITHUB_TOKEN",
		"url: https://x\nheaders:\n  X-Repo: ${{ github.repository }}\n":                  "may use ${{ secrets.NAME }} and no other expression",
		"url: https://x\nheaders:\n  Mcp-Session-Id: x\n":                                 "is set by Anorak's MCP client",
		"url: https://x\nheaders:\n  Content-Type: x\n":                                   "is set by Anorak's MCP client",
		"url: https://x\nheaders:\n  'X Y': x\n":                                          "isn't a header name",
		"url: https://x\nheaders:\n  X-A: a\n  x-a: b\n":                                  "is set twice",
		"url: https://x\nheaders:\n  X-A: {b: c}\n":                                       "must be text",
		"[a]":                                                                         "must be a mapping",
		"command: npx\nurl: https://x\n":                                              "a url or a command, not both",
		"command: npx\nheaders: {X-A: b}\n":                                           "headers go with a url",
		"url: https://x\nargs: [a]\n":                                                 "args goes with a command",
		"url: https://x\nenv: {A: b}\n":                                               "env goes with a command",
		"command: npx ${{ vars.X }}\n":                                                "command must be written out",
		"command: ../bin/x\n":                                                         "a program on the agent host's PATH",
		"command: npx -y\n":                                                           "a program on the agent host's PATH",
		"command: /usr/../bin/x\n":                                                    "clean absolute path",
		"command: npx\nargs: -y\n":                                                    "args must be a list",
		"command: npx\nargs: [{a: b}]\n":                                              "each of args must be text",
		"command: npx\nargs: ['${{ secrets.T }}']\n":                                  "put a secret in env",
		"command: npx\nenv: [a]\n":                                                    "env must be a mapping",
		"command: npx\nenv: {NODE_OPTIONS: x}\n":                                      "could make the program load other code",
		"command: npx\nenv: {LD_PRELOAD: x}\n":                                        "could make the program load other code",
		"command: npx\nenv: {pythonpath: x}\n":                                        "could make the program load other code",
		"command: npx\nenv: {PATH: x}\n":                                              "is set by the agent host",
		"command: npx\nenv: {1A: x}\n":                                                "isn't a variable name",
		"command: npx\nenv: {A: '${{ github.token }}'}\n":                             "no other expression",
		"command: npx\nenv: {A: '${{ secrets.GITEA_TOKEN }}'}\n":                      "can't use GITEA_TOKEN",
		"url: https://x\nsign-in: team\n":                                             "sign-in can only be person",
		"url: http://x\nsign-in: person\n":                                            "needs an https url",
		"url: https://x#a\nsign-in: person\n":                                         "without a #fragment",
		"command: npx\nsign-in: person\n":                                             "sign-in goes with a url",
		"command: npx\noauth: {client-id: a}\n":                                       "oauth goes with a url",
		"url: https://x\noauth: {client-id: a}\n":                                     "oauth goes with sign-in: person",
		"url: https://x\nsign-in: person\nheaders: {authorization: Bearer a}\n":       "can't go with sign-in: person",
		"url: https://x\nsign-in: person\noauth: [a]\n":                               "oauth must be a mapping",
		"url: https://x\nsign-in: person\noauth: {scopes: [a]}\n":                     "oauth needs client-id",
		"url: https://x\nsign-in: person\noauth: {client-id: '${{ secrets.ID }}'}\n":  "a client ID isn't secret",
		"url: https://x\nsign-in: person\noauth: {client-id: a, client-secret: s3}\n": "must be ${{ secrets.NAME }}",
		"url: https://x\nsign-in: person\noauth: {client-id: a, client-secret: 'x${{ secrets.S }}'}\n":           "must be ${{ secrets.NAME }}",
		"url: https://x\nsign-in: person\noauth: {client-id: a, client-secret: '${{ secrets.GITHUB_TOKEN }}'}\n": "can't use GITHUB_TOKEN",
		"url: https://x\nsign-in: person\noauth: {client-id: a, scopes: chat}\n":                                 "must be a list",
		"url: https://x\nsign-in: person\noauth: {client-id: a, scopes: ['a b']}\n":                              "one written-out scope",
		"url: https://x\nsign-in: person\noauth: {client-id: a, tenant: b}\n":                                    "oauth.tenant isn't an oauth key",
	} {
		_, err := ParseMCPServer("mcp/s.yaml", []byte(src))
		require.Error(t, err, src)
		assert.True(t, strings.HasPrefix(err.Error(), "mcp/s.yaml: "), err.Error())
		assert.Contains(t, err.Error(), msg, src)
	}
	s, err = ParseMCPServer("mcp/slack.yaml", []byte("url: https://mcp.slack.com/mcp\nsign-in: person\nheaders: {X-Team: ops}\noauth:\n  client-id: \"1234.5678\"\n  client-secret: ${{ secrets.SLACK_CLIENT_SECRET }}\n  scopes: [chat:write, chat:write]\n"))
	require.NoError(t, err)
	assert.Equal(t, &MCPServer{
		Name: "slack", URL: "https://mcp.slack.com/mcp", Headers: []MCPHeader{{"X-Team", "ops"}}, SignIn: SignInPerson,
		OAuth: &MCPOAuth{ClientID: "1234.5678", ClientSecret: "SLACK_CLIENT_SECRET", Scopes: []string{"chat:write"}},
	}, s)
	s, err = ParseMCPServer("mcp/linear.yaml", []byte("url: https://mcp.linear.app/mcp\nsign-in: person\n"))
	require.NoError(t, err)
	assert.Nil(t, s.OAuth, "servers that register clients themselves need no oauth:")

	s, err = ParseMCPServer("mcp/github.yaml", []byte("command: npx\nargs: [-y, '@modelcontextprotocol/server-github@2025.4.8']\nenv:\n  GITHUB_PERSONAL_ACCESS_TOKEN: ${{ secrets.GH_MCP }}\n  DEBUG: '0'\n"))
	require.NoError(t, err)
	assert.Equal(t, &MCPServer{Name: "github", Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-github@2025.4.8"}, Env: []MCPHeader{{"DEBUG", "0"}, {"GITHUB_PERSONAL_ACCESS_TOKEN", "${{ secrets.GH_MCP }}"}}}, s)
	assert.True(t, s.IsProgram())
	_, err = ParseMCPServer("mcp/local.yaml", []byte("command: /opt/mcp/bin/server\n"))
	require.NoError(t, err, "an absolute path with no args or env")

	for _, p := range []string{"mcp/Slack.yaml", "mcp/a/b.yaml", "mcp/slack.yml", "nodes/slack.yaml", "mcp/a.b.yaml"} {
		_, err := ParseMCPServer(p, []byte("url: https://x\n"))
		assert.ErrorContains(t, err, "sits directly in mcp/", p)
	}
	_, err = ParseMCPServer("mcp/big.yaml", []byte("url: https://x\ndescription: "+strings.Repeat("x", MaxMCPServerFileSize)+"\n"))
	assert.ErrorContains(t, err, "is over 64 KiB")
}

func TestMCPToolNames(t *testing.T) {
	for name, msg := range map[string]string{
		"slack.post_message":               "",
		"my-jira.Create-Issue":             "",
		"Slack.post":                       "the server in lowercase",
		"my_jira.post":                     "the server in lowercase",
		".post":                            "the server in lowercase",
		"slack.":                           "the tool part",
		"slack.post.message":               "the tool part",
		"slack.post__message":              "no __",
		"slack." + strings.Repeat("x", 44): "",
		"slack." + strings.Repeat("x", 45): "too long",
	} {
		got := CheckMCPToolName(name)
		if msg == "" {
			assert.Empty(t, got, name)
		} else {
			assert.Contains(t, got, msg, name)
		}
	}
	assert.True(t, IsMCPToolName("slack.post"))
	assert.False(t, IsMCPToolName("read_issue"))
	assert.Equal(t, "my-jira__create_issue", MCPEngineName("my-jira", "create_issue"))
	server, tool, ok := ParseMCPEngineName("my-jira__create_issue")
	assert.True(t, ok)
	assert.Equal(t, [2]string{"my-jira", "create_issue"}, [2]string{server, tool})
	_, _, ok = ParseMCPEngineName("read_issue")
	assert.False(t, ok)
}

func TestMCPProgramDigest(t *testing.T) {
	parse := func(src string) *MCPServer {
		s, err := ParseMCPServer("mcp/github.yaml", []byte(src))
		require.NoError(t, err)
		return s
	}
	d := parse("command: npx\nargs: [-y, pkg@1]\nenv:\n  B: ${{ secrets.T }}\n  A: x\n").ProgramDigest()
	assert.Equal(t, d, parse("# same\nenv: {A: x, B: '${{ secrets.T }}'}\nargs:\n  - -y\n  - pkg@1\ncommand: npx\n").ProgramDigest(), "layout and order don't count")
	for _, src := range []string{
		"command: npx\nargs: [-y, pkg@2]\nenv:\n  B: ${{ secrets.T }}\n  A: x\n",
		"command: npx\nargs: [-y, pkg@1]\nenv:\n  B: ${{ secrets.U }}\n  A: x\n",
		"command: npx\nargs: [-y, pkg@1]\nenv:\n  B: ${{ secrets.T }}\n  A: y\n",
		"command: uvx\nargs: [-y, pkg@1]\nenv:\n  B: ${{ secrets.T }}\n  A: x\n",
	} {
		assert.NotEqual(t, d, parse(src).ProgramDigest(), src)
	}
}
