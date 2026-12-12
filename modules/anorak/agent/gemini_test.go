// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parsePolicy reads back the TOML GeminiPolicy writes, as Gemini CLI would: each [[rule]] with its keys.
func parsePolicy(t *testing.T, policy string) []geminiRule {
	t.Helper()
	strs := func(v string) []string {
		var out []string
		for s := range strings.SplitSeq(strings.Trim(v, "[]"), ", ") {
			u, err := strconv.Unquote(s)
			require.NoError(t, err, v)
			out = append(out, u)
		}
		return out
	}
	var rules []geminiRule
	for line := range strings.SplitSeq(policy, "\n") {
		key, v, ok := strings.Cut(line, " = ")
		switch {
		case line == "[[rule]]":
			rules = append(rules, geminiRule{})
		case line == "":
		case !ok || len(rules) == 0:
			require.Fail(t, "not a rule's key", line)
		case key == "toolName":
			rules[len(rules)-1].Tools = strs(v)
		case key == "decision":
			rules[len(rules)-1].Decision = strs(v)[0]
		case key == "priority":
			n, err := strconv.Atoi(v)
			require.NoError(t, err)
			rules[len(rules)-1].Priority = n
		case key == "modes":
			rules[len(rules)-1].Modes = strs(v)
		case key == "argsPattern":
			require.True(t, strings.HasPrefix(v, "'") && strings.HasSuffix(v, "'"), v)
			rules[len(rules)-1].Args = strings.Trim(v, "'")
		case key == "denyMessage":
			rules[len(rules)-1].Message = strs(v)[0]
		default:
			require.Fail(t, "unknown key", line)
		}
	}
	for _, r := range rules {
		require.True(t, len(r.Tools) > 0 && r.Decision != "" && r.Priority > 0, "every rule names its tools, decision and priority: %+v", r)
	}
	return rules
}

// TestGeminiPolicy: a turn's admin policy denies everything it doesn't name; the tools bridge's tools run unasked by
// their exact names, a node turn has nothing else, and a build turn's reads run unasked and the rest asks, with plan mode
// writing only its plan files.
func TestGeminiPolicy(t *testing.T) {
	policy, err := GeminiPolicy([]string{"read_diff", "submit_outputs"}, true)
	require.NoError(t, err)
	assert.Equal(t, []geminiRule{
		{Tools: []string{"*"}, Decision: "deny", Priority: 100, Message: "Not available in Anorak."},
		{Tools: []string{"mcp_anorak_read_diff", "mcp_anorak_submit_outputs"}, Decision: "allow", Priority: 300},
	}, parsePolicy(t, string(policy)))
	assert.Contains(t, string(policy), "toolName = \"*\"\n", "a lone name as a string, as checked")

	policy, err = GeminiPolicy([]string{"read_diff"}, false)
	require.NoError(t, err)
	rules := parsePolicy(t, string(policy))
	want, err := geminiRules([]string{"read_diff"}, false)
	require.NoError(t, err)
	assert.Equal(t, want, rules)
	decide := func(tool, mode, args string) string { // the highest priority rule that matches, as Gemini CLI picks
		best := geminiRule{}
		for _, r := range rules {
			matches := (r.Tools[0] == "*" || strings.Contains(" "+strings.Join(r.Tools, " ")+" ", " "+tool+" ")) &&
				(len(r.Modes) == 0 || r.Modes[0] == mode) && (r.Args == "" || regexp.MustCompile(r.Args).MatchString(args))
			if matches && r.Priority > best.Priority {
				best = r
			}
		}
		return best.Decision
	}
	planFile := "\x00\"file_path\":\"plan1.md\"\x00"
	for _, c := range []struct{ tool, mode, args, want string }{
		{"read_file", "default", "", "allow"},
		{"run_shell_command", "default", "", "ask_user"},
		{"write_file", "default", "", "ask_user"},
		{"mcp_anorak_read_diff", "default", "", "allow"},
		{"mcp_anorak_other", "default", "", "deny"},
		{"invoke_agent", "default", "", "deny"},
		{"exit_plan_mode", "plan", "", "deny"},
		{"run_shell_command", "plan", "", "deny"},
		{"write_file", "plan", "\x00\"file_path\":\"src/main.go\"\x00", "deny"},
		{"write_file", "plan", planFile, "allow"},
		{"replace", "plan", "\x00\"file_path\":\"/home/x/.gemini/tmp/p/s/plans/plan1.md\"\x00", "allow"},
		{"mcp_anorak_read_diff", "plan", "", "allow"},
	} {
		assert.Equal(t, c.want, decide(c.tool, c.mode, c.args), "%s in %s", c.tool, c.mode)
	}

	_, err = GeminiPolicy([]string{"read diff"}, false)
	assert.Error(t, err)
	_, err = GeminiPolicy([]string{`x"]`}, true)
	assert.Error(t, err)
}

// TestGeminiSettings merges Anorak's system settings into what an admin has, keeping the rest, once, in the folder
// Gemini CLI reads on the OS.
func TestGeminiSettings(t *testing.T) {
	assert.Equal(t, "/etc/gemini-cli", geminiSystemDir("linux"))
	assert.Equal(t, "/Library/Application Support/GeminiCli", geminiSystemDir("darwin"))

	merged, err := MergeGeminiSettings(nil)
	require.NoError(t, err)
	require.NoError(t, GeminiSettingsHeld(merged))
	again, err := MergeGeminiSettings(merged)
	require.NoError(t, err)
	assert.Equal(t, string(merged), string(again))

	merged, err = MergeGeminiSettings([]byte(`{"ui":{"theme":"x"},"security":{"auth":{"selectedType":"gemini-api-key"},"folderTrust":{"enabled":true}}}`))
	require.NoError(t, err)
	require.NoError(t, GeminiSettingsHeld(merged))
	assert.Contains(t, string(merged), `"theme": "x"`)
	assert.Contains(t, string(merged), `"folderTrust"`)

	assert.ErrorContains(t, GeminiSettingsHeld([]byte(`{"hooksConfig":{"enabled":false}}`)), "advanced.ignoreLocalEnv")
	assert.ErrorContains(t, GeminiSettingsHeld([]byte(strings.Replace(string(merged), `"oauth-personal"`, `"gemini-api-key"`, 1))), "security.auth.selectedType")
	assert.Error(t, GeminiSettingsHeld([]byte(`not json`)))
	_, err = MergeGeminiSettings([]byte(`{"security":true}`))
	assert.ErrorContains(t, err, "security")
	_, err = MergeGeminiSettings([]byte(`[]`))
	assert.Error(t, err)
}

// TestGeminiEnv presets what an .env file could otherwise set, keeps Code Assist's own endpoint, and trusts only a turn's
// workspace.
func TestGeminiEnv(t *testing.T) {
	turn, outside := geminiEnv("/ws", false), geminiEnv("", false)
	for _, env := range [][]string{turn, outside} {
		for _, key := range []string{
			"GEMINI_CLI_SYSTEM_SETTINGS_PATH", "GEMINI_CLI_SYSTEM_DEFAULTS_PATH", "GEMINI_CLI_TRUSTED_FOLDERS_PATH", "GOOGLE_CLOUD_ACCESS_TOKEN",
			"GOOGLE_APPLICATION_CREDENTIALS", "GEMINI_CLI_AUTH_OVERRIDE", "GEMINI_FORCE_ENCRYPTED_FILE_STORAGE", "GOOGLE_GEMINI_BASE_URL",
			"GOOGLE_VERTEX_BASE_URL", "GOOGLE_GENAI_USE_VERTEXAI", "GOOGLE_GENAI_USE_GCA", "GEMINI_API_KEY", "GOOGLE_API_KEY", "GEMINI_MODEL",
			"NODE_OPTIONS", "NODE_TLS_REJECT_UNAUTHORIZED", "HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY", "https_proxy", "http_proxy",
			"all_proxy", "no_proxy",
		} {
			assert.Contains(t, env, key+"=")
		}
		assert.Contains(t, env, "CODE_ASSIST_ENDPOINT=https://cloudcode-pa.googleapis.com", "Gemini CLI takes an empty one as it is")
		assert.NotContains(t, strings.Join(env, "\n"), "GOOGLE_CLOUD_PROJECT", "the person's own")
	}
	assert.Contains(t, turn, "GEMINI_CLI_TRUST_WORKSPACE=true")
	assert.Contains(t, outside, "GEMINI_CLI_TRUST_WORKSPACE=false")
	assert.Contains(t, outside, "NO_BROWSER=true")
}
