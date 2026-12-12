// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"os"
	"path/filepath"
	"slices"

	"gitea.dev/modules/json"
)

// EngineOpenCode is OpenCode, on the generic ACP engine.
const EngineOpenCode = "opencode"

type openCodeRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

func ocRule(effect string) func(action string, resource ...string) openCodeRule {
	return func(action string, resource ...string) openCodeRule {
		r := openCodeRule{Action: action, Resource: "*", Effect: effect}
		if len(resource) > 0 {
			r.Resource = resource[0]
		}
		return r
	}
}

var (
	ocAllow, ocAsk, ocDeny = ocRule("allow"), ocRule("ask"), ocRule("deny")
	// openCodeReads run unasked; openCodeAsks wait for Anorak's approval; no other tool of OpenCode's own runs.
	openCodeReads = []string{"read", "glob", "grep", "skill"}
	openCodeAsks  = []string{"edit", "write", "shell", "webfetch", "websearch"}
)

type openCodeAgent struct {
	Permissions []openCodeRule `json:"permissions"`
}

type openCodeConfig struct {
	Snapshots    bool           `json:"snapshots"`
	Update       string         `json:"update"`
	Share        string         `json:"share"`
	Automations  bool           `json:"automations"`
	DefaultAgent string         `json:"default_agent"`
	Instructions []string       `json:"instructions,omitempty"`
	Permissions  []openCodeRule `json:"permissions"`
	Policies     []openCodeRule `json:"policies"`
	Agents       struct {
		Build openCodeAgent `json:"build"`
		Plan  openCodeAgent `json:"plan"`
	} `json:"agents"`
	Provider map[string]openCodeProvider `json:"provider,omitempty"`
}

type openCodeProvider struct {
	NPM     string                       `json:"npm"`
	Name    string                       `json:"name"`
	Options openCodeProviderOptions      `json:"options"`
	Models  map[string]openCodeModelName `json:"models"`
}

type openCodeProviderOptions struct {
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey,omitempty"`
}

type openCodeModelName struct {
	Name string `json:"name"`
}

// openCodeAnorak matches Anorak's tools, which reach OpenCode as tools of the tools bridge's MCP server, "anorak".
const openCodeAnorak = "anorak_*"

// openCodeEnv is the environment OpenCode runs with, for a run in the workspace dir ("" outside one) and in a node turn
// or not. Its config, applied over the person's own, decides with rules what the model is offered and what asks, and
// with policies, which nothing in the person's config overrides, what never runs unasked or at all. A repository's
// config is ignored: its plugins and MCP servers would run before any rule.
func openCodeEnv(dir string, node bool) []string {
	return openCodeEnvOf(buildOpenCodeConfig(dir, node))
}

// openCodeServerEnv is openCodeEnv with the turn's model server as OpenCode's provider "anorak", on the OpenAI-style
// package OpenCode bundles, its key read from ModelServerKeyEnv rather than written into the config.
func openCodeServerEnv(dir string, node bool, s *LeaseModelServer, model string) []string {
	config := buildOpenCodeConfig(dir, node)
	p := openCodeProvider{
		NPM: "@ai-sdk/openai-compatible", Name: s.Name, Options: openCodeProviderOptions{BaseURL: ServerAPIBase(s.URL, KindChat)},
		Models: map[string]openCodeModelName{model: {Name: model}},
	}
	if s.Key != "" {
		p.Options.APIKey = "{env:" + ModelServerKeyEnv + "}"
	}
	config.Provider = map[string]openCodeProvider{ServerProvider: p}
	return append(openCodeEnvOf(config), "OPENCODE_DISABLE_FREE_MODELS=1") // its titles could go to one, outside the server
}

func buildOpenCodeConfig(dir string, node bool) openCodeConfig {
	reads := func(effect func(string, ...string) openCodeRule) []openCodeRule {
		var out []openCodeRule
		for _, a := range openCodeReads {
			out = append(out, effect(a))
		}
		return append(out, ocAsk("read", "*.env"), ocAsk("read", "*.env.*"), ocAllow("read", "*.env.example")) // OpenCode's own
	}
	policies := []openCodeRule{
		ocDeny("provider.use", "claude-agent"),                   // Claude Code runs as Anorak's own engine
		ocDeny("experimental.permission.save"),                   // no "Always allow", and none stored before counts
		ocDeny("experimental.server.pair"), ocDeny("plugin.use"), // plugins can answer approvals themselves
		ocDeny("mcp.use"), ocAllow("mcp.use", "anorak"),
	}
	var build, plan []openCodeRule
	if node {
		build = []openCodeRule{ocDeny("*"), ocAllow(openCodeAnorak)}
		plan = build
		policies = append(policies, ocDeny("tool.use"), ocAllow("tool.use", openCodeAnorak+":*"))
	} else {
		plan = append(append([]openCodeRule{ocDeny("*")}, reads(ocAllow)...), ocAllow(openCodeAnorak))
		build = append([]openCodeRule{ocDeny("*")}, reads(ocAllow)...)
		for _, a := range openCodeAsks {
			build = append(build, ocAsk(a))
		}
		build = append(build, ocAllow(openCodeAnorak))
		policies = append(policies, ocDeny("tool.use"))
		for _, a := range slices.Concat(openCodeReads, openCodeAsks, []string{openCodeAnorak}) {
			policies = append(policies, ocAllow("tool.use", a+":*"))
		}
		policies = append(policies, ocDeny("experimental.tool.auto")) // asks, whatever a rule says
		for _, a := range slices.Concat(openCodeReads, []string{openCodeAnorak}) {
			policies = append(policies, ocAllow("experimental.tool.auto", a+":*"))
		}
	}
	config := openCodeConfig{Update: "disable", Share: "disabled", DefaultAgent: "build", Permissions: build, Policies: policies}
	config.Agents.Build.Permissions, config.Agents.Plan.Permissions = build, plan
	if instructions := repoInstructions(dir); instructions != "" { // the repository's config is off, and its instructions with it
		config.Instructions = []string{instructions}
	}
	return config
}

func openCodeEnvOf(config openCodeConfig) []string {
	content, err := json.Marshal(&config)
	if err != nil {
		panic(err) // a fixed shape
	}
	return []string{
		"OPENCODE_CONFIG_CONTENT=" + string(content), "OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_AUTOUPDATE=1",
	}
}

// repoInstructions is the repository's AGENTS.md, else its CLAUDE.md, as OpenCode reads them, empty when it has neither.
func repoInstructions(dir string) string {
	if dir == "" {
		return ""
	}
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		if p := filepath.Join(dir, name); fileExists(p) {
			return p
		}
	}
	return ""
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}
