// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"fmt"
	"regexp"
)

// EngineAntigravity is Antigravity CLI, `agy`, on the generic ACP engine.
const EngineAntigravity = "antigravity"

// AntigravityTurnRe is the name of a turn's own settings folder and agent, which the launcher makes for one turn and
// removes after it: random, as a repository's .agents/agents/<name>.md would replace a home agent of the same name.
var AntigravityTurnRe = regexp.MustCompile(`^anorak-[0-9a-f]{16}$`)

// AntigravityRefused are the files at the top of a workspace that make Antigravity CLI 1.5.27 run a repository's code
// before anything asks: its hooks, plugins (hooks and MCP servers) and MCP servers, in the folder it reads them from
// now and the one it read them from before.
var AntigravityRefused = []string{
	".agents/hooks.json", ".agents/plugins", ".agents/plugins.json", ".agents/mcp_config.json",
	".agent/hooks.json", ".agent/plugins", ".agent/plugins.json", ".agent/mcp_config.json",
}

// AntigravitySettings are the settings a turn's own folder gives Antigravity CLI in place of the person's own, which
// `--cli_dir_name` points it at: everything that changes something asks, so through Anorak. Over ACP it applies only
// toolPermission and the mode, not the permissions rules.
func AntigravitySettings() []byte {
	return []byte(`{"toolPermission":"request-review","agentMode":""}` + "\n")
}

// AntigravityAgent is the custom agent a node or read-only turn runs as, its tools Anorak's alone in a node turn and
// those plus read_file in a planning or review turn. Its body replaces Antigravity CLI's own system prompt; Anorak's
// instructions come in the prompt.
func AntigravityAgent(name string, node bool) ([]byte, error) {
	if !AntigravityTurnRe.MatchString(name) {
		return nil, fmt.Errorf("%q is not a turn's agent name", name)
	}
	tools, what := "tools:\n  - read_file\n", "You plan or review: read files by their path. You can't change anything or run commands."
	if node {
		tools, what = "tools: []\n", "You work only through the tools you are given."
	}
	return fmt.Appendf(nil, "---\nname: %s\ndescription: An Anorak turn\n%smainAgent: true\nsubagent: false\n---\n%s The task's instructions come in the prompt.\n", name, tools, what), nil
}

// AntigravityNoUpdate turns Antigravity CLI's own updates off, as the host installs it pinned: without it its sign-in
// check, `agy usage --json`, replaces the program with Google's newest release. 1.5.27 takes only "true".
const AntigravityNoUpdate = "AGY_CLI_DISABLE_AUTO_UPDATE=true"

// antigravityEnv is Antigravity CLI's environment beyond the sandbox's.
func antigravityEnv(string, bool) []string {
	return []string{AntigravityNoUpdate}
}
