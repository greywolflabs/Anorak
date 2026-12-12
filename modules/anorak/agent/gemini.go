// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/json"
)

// EngineGemini is Gemini CLI, on the generic ACP engine.
const EngineGemini = "gemini"

// geminiBridge is the tools bridge's MCP server, runner.BridgeServerName, which Gemini CLI's tool names carry.
const geminiBridge = "anorak"

// GeminiSystemDir holds Gemini CLI's system settings, which beat every other settings, and which it reads only while
// root alone may change the file and every folder above it. A .toml in its policies folder would replace the admin
// policy Anorak passes.
var GeminiSystemDir = geminiSystemDir(runtime.GOOS)

// geminiSystemDir is where Gemini CLI 0.73.0 reads its system settings and policies on the OS (Storage.getSystemConfigDir).
func geminiSystemDir(goos string) string {
	if goos == "darwin" {
		return "/Library/Application Support/GeminiCli"
	}
	return "/etc/gemini-cli"
}

// geminiSystemSettings are what `agent-runner gemini-setup` writes into GeminiSystemDir's settings.json, and what a host
// checks there before Gemini CLI runs: a repository's hooks, discovered tools and .env, self-update, telemetry, "Always
// allow" and YOLO mode off, the Google sign-in alone, and AGENTS.md read as GEMINI.md is.
func geminiSystemSettings() map[string]any {
	return map[string]any{
		"hooksConfig": map[string]any{"enabled": false},
		"tools":       map[string]any{"discoveryCommand": "", "callCommand": ""},
		"advanced":    map[string]any{"ignoreLocalEnv": true},
		"general":     map[string]any{"enableAutoUpdate": false, "enableAutoUpdateNotification": false},
		"telemetry":   map[string]any{"enabled": false}, // a repository could send it to its own collector
		"security": map[string]any{
			"disableAlwaysAllow": true, "enablePermanentToolApproval": false, "disableYoloMode": true,
			"auth": map[string]any{"selectedType": "oauth-personal"},
		},
		"context": map[string]any{"fileName": []any{"GEMINI.md", "AGENTS.md"}},
	}
}

// GeminiSettingsHeld reports which of Anorak's system settings the settings.json content lacks, nil when it has every
// one; it may hold more.
func GeminiSettingsHeld(content []byte) error {
	var have map[string]any
	if err := json.Unmarshal(content, &have); err != nil {
		return fmt.Errorf("Gemini CLI's system settings aren't JSON: %w", err)
	}
	return settingsHeld(have, geminiSystemSettings(), "")
}

func settingsHeld(have, want map[string]any, prefix string) error {
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if sub, ok := want[k].(map[string]any); ok {
			got, _ := have[k].(map[string]any)
			if err := settingsHeld(got, sub, prefix+k+"."); err != nil {
				return err
			}
		} else if !reflect.DeepEqual(have[k], want[k]) {
			return fmt.Errorf("Gemini CLI's system settings need %s%s = %v", prefix, k, want[k])
		}
	}
	return nil
}

// MergeGeminiSettings is the settings.json content with Anorak's system settings set, keeping the rest; empty content
// is none.
func MergeGeminiSettings(content []byte) ([]byte, error) {
	have := map[string]any{}
	if len(bytes.TrimSpace(content)) > 0 {
		if err := json.Unmarshal(content, &have); err != nil {
			return nil, fmt.Errorf("Gemini CLI's system settings aren't a JSON object: %w", err)
		}
		if have == nil {
			return nil, errors.New("Gemini CLI's system settings aren't a JSON object")
		}
	}
	if err := mergeSettings(have, geminiSystemSettings(), ""); err != nil {
		return nil, err
	}
	b, err := json.MarshalDeterministic(have)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		return nil, err
	}
	return append(out.Bytes(), '\n'), nil
}

func mergeSettings(have, want map[string]any, prefix string) error {
	for k, v := range want {
		sub, ok := v.(map[string]any)
		if !ok {
			have[k] = v
			continue
		}
		if have[k] == nil {
			have[k] = map[string]any{}
		}
		got, ok := have[k].(map[string]any)
		if !ok {
			return fmt.Errorf("Gemini CLI's system settings have %s%s, which isn't an object", prefix, k)
		}
		if err := mergeSettings(got, sub, prefix+k+"."); err != nil {
			return err
		}
	}
	return nil
}

// geminiPresets are in every Gemini CLI run's environment: an .env file sets only what isn't set, and a workspace's is
// refused, so the home's may change none of where Gemini CLI's settings come from, how it signs in or where it sends
// requests. Empty is its default for each, as it reads them.
var geminiPresets = []string{
	"GEMINI_CLI_SYSTEM_SETTINGS_PATH=", "GEMINI_CLI_SYSTEM_DEFAULTS_PATH=", "GEMINI_CLI_TRUSTED_FOLDERS_PATH=",
	"CODE_ASSIST_ENDPOINT=https://cloudcode-pa.googleapis.com", "CODE_ASSIST_API_VERSION=", // an empty endpoint is taken as it is
	"GOOGLE_GEMINI_BASE_URL=", "GOOGLE_VERTEX_BASE_URL=", "GOOGLE_GENAI_USE_VERTEXAI=", "GOOGLE_GENAI_USE_GCA=",
	"GOOGLE_CLOUD_ACCESS_TOKEN=", "GOOGLE_APPLICATION_CREDENTIALS=", "google_application_credentials=",
	"GEMINI_CLI_AUTH_OVERRIDE=", "GEMINI_FORCE_ENCRYPTED_FILE_STORAGE=", "GEMINI_API_KEY=", "GOOGLE_API_KEY=", "GEMINI_MODEL=",
	"NODE_OPTIONS=", "NODE_PATH=", "NODE_TLS_REJECT_UNAUTHORIZED=", "LD_PRELOAD=", "LD_LIBRARY_PATH=", "LD_AUDIT=",
	"HTTPS_PROXY=", "HTTP_PROXY=", "ALL_PROXY=", "NO_PROXY=", "https_proxy=", "http_proxy=", "all_proxy=", "no_proxy=",
}

// geminiEnv is the environment Gemini CLI runs with, for a run in the workspace dir ("" outside one). A turn trusts the
// workspace, without which no MCP server starts, the tools bridge's included; the sign-in terminal and the checks
// don't, and show the sign-in's link rather than open a browser. A node turn differs only by its admin policy.
func geminiEnv(dir string, _ bool) []string {
	if dir == "" {
		return append(slices.Clone(geminiPresets), "NO_BROWSER=true", "GEMINI_CLI_TRUST_WORKSPACE=false")
	}
	return append(slices.Clone(geminiPresets), "GEMINI_CLI_TRUST_WORKSPACE=true")
}

// geminiRule is a rule of Gemini CLI's policy engine.
type geminiRule struct {
	Tools    []string
	Decision string
	Priority int
	Modes    []string
	Args     string // a regular expression on the call's arguments
	Message  string
}

var (
	geminiToolRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	// geminiReads run unasked; geminiAsks wait for Anorak's approval; no other tool of Gemini CLI's own runs.
	geminiReads = []string{"read_file", "list_directory", "glob", "grep_search", "update_topic"}
	geminiAsks  = []string{"write_file", "replace", "run_shell_command", "web_fetch", "google_web_search"}
	// geminiPlanFiles are its plan mode's own plan files, the only writes there: a bare name, which its tools put in its
	// plans folder under GEMINI_CLI_HOME, or that folder's path, as its own plan policy matches them.
	geminiPlanFiles = []string{
		`\x00"file_path":"[\w-]+\.md"\x00`,
		`\x00"file_path":"[^"]+[\\/]+\.gemini[\\/]+tmp[\\/]+[\w-]+[\\/]+[\w-]+[\\/]+plans[\\/]+[\w-]+\.md"\x00`,
	}
)

// geminiRules are a turn's admin policy: everything denied but what it names, which also hides the rest from the
// model. The tools bridge's tools, tools, run unasked, each named in full, as Gemini CLI 0.73.0 lets a call through only
// by its exact name. A node turn has nothing else; any other turn has the reads unasked and the rest asking, and in
// plan mode, which a planning or review turn runs in, the plan files alone written. Anorak picks the mode.
func geminiRules(tools []string, node bool) ([]geminiRule, error) {
	anorak := make([]string, 0, len(tools))
	for _, t := range tools {
		if !geminiToolRe.MatchString(t) {
			return nil, fmt.Errorf("a Gemini CLI policy can't name the tool %q", t)
		}
		anorak = append(anorak, "mcp_"+geminiBridge+"_"+t)
	}
	rules := []geminiRule{{Tools: []string{"*"}, Decision: "deny", Priority: 100, Message: "Not available in Anorak."}}
	if len(anorak) > 0 {
		rules = append(rules, geminiRule{Tools: anorak, Decision: "allow", Priority: 300})
	}
	if node {
		return rules, nil
	}
	plan := []string{"plan"}
	rules = append(rules,
		geminiRule{Tools: geminiReads, Decision: "allow", Priority: 200},
		geminiRule{Tools: geminiAsks, Decision: "ask_user", Priority: 200},
		geminiRule{Tools: []string{"enter_plan_mode", "exit_plan_mode"}, Decision: "deny", Priority: 300},
		geminiRule{Tools: geminiAsks, Decision: "deny", Priority: 250, Modes: plan, Message: "Plan mode changes nothing in Anorak."},
	)
	for _, p := range geminiPlanFiles {
		rules = append(rules, geminiRule{Tools: []string{"write_file", "replace"}, Decision: "allow", Priority: 260, Modes: plan, Args: p})
	}
	return rules, nil
}

// GeminiPolicy is the admin policy file a Gemini CLI turn runs with, from the names of the tools bridge's tools. Gemini
// CLI skips a file it can't read without a word, so it is built only from these rules.
func GeminiPolicy(tools []string, node bool) ([]byte, error) {
	rules, err := geminiRules(tools, node)
	if err != nil {
		return nil, err
	}
	list := func(ss []string) string {
		q := make([]string, len(ss))
		for i, s := range ss {
			q[i] = strconv.Quote(s)
		}
		return "[" + strings.Join(q, ", ") + "]"
	}
	var b strings.Builder
	for _, r := range rules {
		names := list(r.Tools)
		if len(r.Tools) == 1 {
			names = strconv.Quote(r.Tools[0])
		}
		fmt.Fprintf(&b, "[[rule]]\ntoolName = %s\ndecision = %q\npriority = %d\n", names, r.Decision, r.Priority)
		if len(r.Modes) > 0 {
			fmt.Fprintf(&b, "modes = %s\n", list(r.Modes))
		}
		if r.Args != "" {
			fmt.Fprintf(&b, "argsPattern = '%s'\n", r.Args) // a literal string: its backslashes stay
		}
		if r.Message != "" {
			fmt.Fprintf(&b, "denyMessage = %q\n", r.Message)
		}
		b.WriteString("\n")
	}
	return []byte(b.String()), nil
}
