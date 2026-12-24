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

// antigravityURL is Google's own download of the checked release, the one tools/install.sh installs; each SHA-256 was
// worked out from the archive once it matched Google's published SHA-512, which the script checks.
const antigravityURL = "https://storage.googleapis.com/antigravity-public/antigravity-cli/1.5.27-6126849739325440/"

// EnginePin is the download a host installs an engine of Anorak's own from when someone connects it there and the
// host's config names no program for it, as Install does an agent from the ACP list: Antigravity CLI's alone. A
// variable for tests, which pin a download of their own.
var EnginePin = enginePin

func enginePin(name string) (ACPAgent, bool) {
	if name != EngineAntigravity {
		return ACPAgent{}, false
	}
	download := func(file, sum string) ACPDownload {
		return ACPDownload{URL: antigravityURL + file, SHA256: sum, Source: SourceAdmin, Cmd: "antigravity"}
	}
	return ACPAgent{ID: EngineAntigravity, Name: "Antigravity", Version: "1.5.27", Revision: 1, Kind: ACPBinary, Downloads: map[string]ACPDownload{
		"linux-x86_64":   download("linux-x64/cli_linux_x64.tar.gz", "7265b9b1ce68fce4e5b29e12bcfbb2c67a04c675d5b1f7698ed6d693e93422d2"),
		"linux-aarch64":  download("linux-arm/cli_linux_arm64.tar.gz", "bd48b7c4d813475221540ed0dc6e1b7bdc5403f7a7542dab0a7f420bd44ae54d"),
		"darwin-aarch64": download("darwin-arm/cli_mac_arm64.tar.gz", "911dbc2c047cda9bf7fd70e383fe4d6f6ca57d051d17104a1b357ed70ba4ac18"),
	}}, true
}

// IsEnginePin reports whether pin is its engine's EnginePin, at any revision: what a host may run in its place.
func IsEnginePin(pin ACPAgent) bool {
	own, ok := EnginePin(pin.ID)
	if !ok {
		return false
	}
	own.Revision = pin.Revision
	return ACPAgentsDigest([]ACPAgent{own}) == ACPAgentsDigest([]ACPAgent{pin})
}
