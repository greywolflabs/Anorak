// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewMCPServerDraft(t *testing.T) {
	d, err := newMCPServerDraft("mcp/slack.yaml", MCPServerFields{URL: " https://mcp.example.com/slack/mcp ", Description: "Team Slack", Secret: "SLACK_BOT_TOKEN"})
	require.NoError(t, err)
	assert.Equal(t, "create", d.Op)
	assert.Contains(t, d.Content, "  Authorization: Bearer ${{ secrets.SLACK_BOT_TOKEN }}\n")
	assert.Equal(t, &MCPServerMeta{Description: "Team Slack"}, d.Server)
	for f, msg := range map[MCPServerFields]string{
		{URL: "mcp.example.com"}:                       "url must be an http or https address",
		{URL: "http://x/mcp", Secret: "T"}:             "uses a secret, so url must be https",
		{URL: "https://x/mcp", Secret: "GITHUB_TOKEN"}: "can't use GITHUB_TOKEN",
		{URL: "https://x/mcp", Secret: "MY TOKEN"}:     "isn't a secret name",
	} {
		_, err := newMCPServerDraft("mcp/x.yaml", f)
		assert.ErrorContains(t, err, msg, f.URL)
	}
	for _, c := range []struct {
		in  NewFileInput
		msg string
	}{
		{NewFileInput{Path: "mcp/Slack.yaml", MCP: &MCPServerFields{}}, "a server's name has lowercase letters"},
		{NewFileInput{Path: "mcp/slack.yaml", MCP: &MCPServerFields{}, Kind: "tool"}, "a server's name has lowercase letters"},
		{NewFileInput{Path: "mcp/slack.yaml", MCP: &MCPServerFields{}, Source: "a.yaml"}, "a server's name has lowercase letters"},
		{NewFileInput{Path: "mcp/slack.yaml"}, "a file in mcp/ is an MCP server"},
	} {
		_, err := NewPipelineFile(t.Context(), c.in)
		assert.ErrorContains(t, err, c.msg, c.in.Path) // refused before the repo is read
	}
}

func TestApplyMCPServerEdits(t *testing.T) {
	const src = "url: http://mcp.example.com/mcp # the gateway\nheaders:\n  X-Sig: ${{ secrets.A }}:${{ secrets.B }}\n"
	_, err := ApplyMCPServerEdits("mcp/s.yaml", []byte("url: http://x\n"), []MCPServerEditOp{{Op: "set_header", Name: "Authorization", Value: "Bearer", Secret: "T"}})
	var refused *MCPEditError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, MCPEditError{Field: "headers.Authorization", Message: "headers.Authorization uses a secret, so url must be https"}, *refused)

	out, err := ApplyMCPServerEdits("mcp/s.yaml", []byte(src), []MCPServerEditOp{
		{Op: "set_header", Name: "Authorization", Value: "Bearer", Secret: "T"}, // invalid until the url turns https
		{Op: "set_field", Field: "url", Value: "https://mcp.example.com/mcp"},
	})
	require.NoError(t, err, "a batch is read once, at its end")
	assert.Equal(t, "url: https://mcp.example.com/mcp # the gateway\nheaders:\n  X-Sig: ${{ secrets.A }}:${{ secrets.B }}\n  Authorization: Bearer ${{ secrets.T }}\n", string(out))

	v := BuildMCPServerView("mcp/s.yaml", out)
	assert.Equal(t, []MCPHeaderRow{
		{Name: "Authorization", Value: "Bearer ${{ secrets.T }}", Text: "Bearer", Secret: "T"},
		{Name: "X-Sig", Value: "${{ secrets.A }}:${{ secrets.B }}", Raw: true},
	}, v.Headers)
	assert.Contains(t, BuildMCPServerView("mcp/s.yaml", []byte("description: x\n")).Problem, "url or command is required")

	_, err = ApplyMCPServerEdits("mcp/s.yaml", out, []MCPServerEditOp{{Op: "set_field", Field: "url", Value: "ftp://x"}})
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, "url", refused.Field)
	_, err = ApplyMCPServerEdits("mcp/s.yaml", out, []MCPServerEditOp{{Op: "rename_header", Name: "X-Sig", To: "authorization"}})
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, MCPEditError{Field: "headers.X-Sig", Message: "a header Authorization already exists"}, *refused)

	prog, err := ApplyMCPServerEdits("mcp/s.yaml", out, []MCPServerEditOp{
		{Op: "set_field", Field: "command", Value: "npx"},
		{Op: "remove_field", Field: "url"},
		{Op: "remove_field", Field: "headers"},
		{Op: "set_args", Values: []string{"-y", "server-github"}},
		{Op: "set_env", Name: "GITHUB_TOKEN_FOR_MCP", Secret: "GH_MCP"},
	})
	require.NoError(t, err, "a url server turns into a program in one batch")
	v = BuildMCPServerView("mcp/s.yaml", prog)
	assert.Equal(t, "npx", v.Command)
	assert.Equal(t, []string{"-y", "server-github"}, v.Args)
	assert.Equal(t, []MCPHeaderRow{{Name: "GITHUB_TOKEN_FOR_MCP", Value: "${{ secrets.GH_MCP }}", Secret: "GH_MCP"}}, v.Env)
	assert.False(t, v.ArgsRaw)
	assert.True(t, BuildMCPServerView("mcp/s.yaml", []byte("command: x\nargs: ['a ', '']\n")).ArgsRaw, "the form can't show these")
	_, err = ApplyMCPServerEdits("mcp/s.yaml", prog, []MCPServerEditOp{{Op: "set_env", Name: "NODE_OPTIONS", Value: "--require x"}})
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, "env.NODE_OPTIONS", refused.Field)

	personal, err := ApplyMCPServerEdits("mcp/s.yaml", out, []MCPServerEditOp{
		{Op: "set_sign_in", Value: "person"},
		{Op: "set_oauth", Value: "1234.5678", Secret: "SLACK_CLIENT_SECRET"},
	})
	require.NoError(t, err, "each person's own connection drops the Authorization header")
	assert.Equal(t, "url: https://mcp.example.com/mcp # the gateway\nsign-in: person\noauth:\n  client-id: '1234.5678'\n  client-secret: ${{ secrets.SLACK_CLIENT_SECRET }}\n"+
		"headers:\n  X-Sig: ${{ secrets.A }}:${{ secrets.B }}\n", string(personal))
	v = BuildMCPServerView("mcp/s.yaml", personal)
	assert.Equal(t, []string{"person", "1234.5678", "SLACK_CLIENT_SECRET"}, []string{v.SignIn, v.ClientID, v.SecretFrom})
	appless, err := ApplyMCPServerEdits("mcp/s.yaml", personal, []MCPServerEditOp{{Op: "set_oauth", Value: "1234.5678"}})
	require.NoError(t, err)
	assert.NotContains(t, string(appless), "client-secret", "an app without a secret")
	appless, err = ApplyMCPServerEdits("mcp/s.yaml", personal, []MCPServerEditOp{{Op: "set_oauth"}})
	require.NoError(t, err)
	assert.NotContains(t, string(appless), "oauth", "no client ID: no app")
	back, err := ApplyMCPServerEdits("mcp/s.yaml", personal, []MCPServerEditOp{{Op: "set_sign_in"}})
	require.NoError(t, err)
	assert.Equal(t, "url: https://mcp.example.com/mcp # the gateway\nheaders:\n  X-Sig: ${{ secrets.A }}:${{ secrets.B }}\n", string(back), "the secret again: sign-in and its app go")
	_, err = ApplyMCPServerEdits("mcp/s.yaml", personal, []MCPServerEditOp{{Op: "set_oauth", Value: "x", Secret: "not a name"}})
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, "oauth", refused.Field)
}

func TestMCPServerUsers(t *testing.T) {
	files := map[string][]byte{
		"notify.yaml": []byte("jobs:\n  notify:\n    runs-on: anorak\n    steps:\n      - uses: anorak/tool@v1\n        with:\n          tool: slack.post_message # the team channel\n" +
			"  triage:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with:\n          engine: claude\n          prompt: hi\n          tools: read_issue,slack.search , jira.find\n" +
			"  review:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/review.yaml\n        with:\n          extra: slack.read\n          channel: slack.example\n"),
		"nodes/review.yaml": []byte("inputs:\n  extra:\n    type: list\n    default: slack.history\n  channel:\n    type: string\nruns:\n  using: anorak/agent@v1\n  with:\n    engine: claude\n    prompt: hi ${{ inputs.channel }}\n    tools: read_diff, ${{ inputs.extra }}\n"),
		"nodes/post.yaml":   []byte("runs:\n  using: anorak/tool@v1\n  with:\n    tool: slack.post_message\n"),
		"other.yaml":        []byte("jobs:\n  o:\n    runs-on: x\n    steps:\n      - run: echo https://slack.com\n"),
		"lint.yaml":         []byte("rules:\n  slack.x: 1\n"),
	}
	none := func(string) bool { return false }
	users, refs, err := mcpServerUsers(files, nil, "mcp/slack.yaml", none)
	require.NoError(t, err)
	assert.Equal(t, []FileCaller{{File: "nodes/post.yaml"}, {File: "nodes/review.yaml"}, {File: "notify.yaml", Node: "notify"}, {File: "notify.yaml", Node: "triage"}, {File: "notify.yaml", Node: "review"}}, users,
		"tool nodes, agent tools and the inputs an agent node file's tools read, in pipeline and node files; never another input")
	jira, _, err := mcpServerUsers(files, nil, "mcp/jira.yaml", none)
	require.NoError(t, err)
	assert.Equal(t, []FileCaller{{File: "notify.yaml", Node: "triage"}}, jira)

	byFile := func(file string) []mcpRef {
		var out []mcpRef
		for _, r := range refs {
			if r.File == file {
				out = append(out, r)
			}
		}
		return out
	}
	content, err := renameMCPServerRefs(files["notify.yaml"], byFile("notify.yaml"), "slack", "team")
	require.NoError(t, err)
	assert.Equal(t, strings.NewReplacer("slack.post", "team.post", "slack.search", "team.search", "slack.read", "team.read").Replace(string(files["notify.yaml"])), string(content), "comments, spacing and other inputs kept")
	content, err = renameMCPServerRefs(files["nodes/review.yaml"], byFile("nodes/review.yaml"), "slack", "team")
	require.NoError(t, err)
	assert.Equal(t, strings.Replace(string(files["nodes/review.yaml"]), "slack.history", "team.history", 1), string(content))

	_, _, err = mcpServerUsers(files, []string{"huge.yaml"}, "mcp/slack.yaml", none)
	assert.ErrorContains(t, err, "huge.yaml is too large to check whether it uses the MCP server slack")
	files["broken.yaml"] = []byte("jobs: [\n  tool: slack.post")
	_, _, err = mcpServerUsers(files, nil, "mcp/slack.yaml", none)
	assert.ErrorContains(t, err, "broken.yaml can't be read whole, so it may use the MCP server slack")
	_, _, err = mcpServerUsers(files, nil, "mcp/jira.yaml", none)
	assert.NoError(t, err, "a broken file that doesn't name it is fine")
	delete(files, "broken.yaml")
	files["nodes/bad.yaml"] = []byte("runs: [slack.post")
	files["uses-bad.yaml"] = []byte("jobs:\n  b:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/bad.yaml\n        with:\n          tools: jira.find\n")
	_, _, err = mcpServerUsers(files, nil, "mcp/slack.yaml", none)
	assert.ErrorContains(t, err, "nodes/bad.yaml can't be read whole")
	_, _, err = mcpServerUsers(files, nil, "mcp/jira.yaml", none)
	assert.ErrorContains(t, err, "uses-bad.yaml uses nodes/bad.yaml in node b, which can't be read")
	_, _, err = mcpServerUsers(files, nil, "mcp/jira.yaml", func(p string) bool { return p == "uses-bad.yaml" || p == "nodes/bad.yaml" })
	assert.NoError(t, err, "files in the changes are skipped")
	files["listed.yaml"] = []byte("jobs:\n  l:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with:\n          tools: [read_issue, slack.search]\n")
	_, _, err = mcpServerUsers(files, nil, "mcp/slack.yaml", func(p string) bool { return p == "uses-bad.yaml" || p == "nodes/bad.yaml" })
	assert.ErrorContains(t, err, "listed.yaml writes with.tools as a YAML list", "a list Actions refuses can't be rewritten, so it refuses")
	delete(files, "listed.yaml")
	files["nodes/listed.yaml"] = []byte("inputs:\n  extra:\n    type: list\n    default: slack.history\nruns:\n  using: anorak/agent@v1\n  with:\n    engine: claude\n    prompt: hi\n    tools: ['${{ inputs.extra }}']\n")
	skipBad := func(p string) bool { return p == "uses-bad.yaml" || p == "nodes/bad.yaml" }
	_, _, err = mcpServerUsers(files, nil, "mcp/slack.yaml", skipBad)
	assert.ErrorContains(t, err, "nodes/listed.yaml writes runs.with.tools as a YAML list", "an input default the listed tools read")
	files["nodes/listed.yaml"] = []byte(strings.Replace(string(files["nodes/listed.yaml"]), "slack.history", "read_diff", 1))
	files["uses-listed.yaml"] = []byte("jobs:\n  u:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/listed.yaml\n        with:\n          extra: slack.search\n")
	_, _, err = mcpServerUsers(files, nil, "mcp/slack.yaml", skipBad)
	assert.ErrorContains(t, err, "nodes/listed.yaml writes runs.with.tools as a YAML list", "a custom node's value the listed tools read")

	for op, want := range map[string][2]string{
		"create": {"ci(mcp): add slack", "add-slack"},
		"update": {"ci(mcp): update slack", "slack"},
		"delete": {"ci(mcp): delete slack", "delete-slack"},
	} {
		title, branch := changesetSuggestion([]ProposalFile{{Path: "mcp/slack.yaml", Op: op}}, nil)
		assert.Equal(t, want, [2]string{title, branch}, op)
	}
}
