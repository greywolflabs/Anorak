// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"net/netip"
	"strings"
	"testing"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCleanServerURL(t *testing.T) {
	for raw, want := range map[string]string{
		"http://localhost:11434":                      "http://localhost:11434",
		"HTTP://GPU.lan:11434/v1/":                    "http://gpu.lan:11434",
		"https://llm.example.com/api/v1":              "https://llm.example.com/api",
		"http://192.168.1.20:8080/":                   "http://192.168.1.20:8080",
		"http://127.0.0.1":                            "http://127.0.0.1",
		"http://[::1]:1234":                           "http://[::1]:1234",
		"http://10.0.0.5:1234/v1/v1":                  "http://10.0.0.5:1234/v1",
		"ftp://gpu.lan":                               "",
		"gpu.lan:11434":                               "",
		"http://user:pw@gpu.lan":                      "",
		"http://gpu.lan/?x=1":                         "",
		"http://gpu.lan/#a":                           "",
		"http://gpu.lan:99999":                        "",
		"http://169.254.169.254":                      "",
		"http://[fe80::1]:80":                         "",
		"http://0.0.0.0:11434":                        "",
		"http://224.0.0.1":                            "",
		"http://" + strings.Repeat("a", MaxServerURL): "",
	} {
		got, err := CleanServerURL(raw)
		assert.Equal(t, want, got, raw)
		assert.Equal(t, want == "", err != nil, raw)
	}

	for addr, allowed := range map[string]bool{
		"127.0.0.1": true, "192.168.1.2": true, "10.1.2.3": true, "100.64.0.1": true, "8.8.8.8": true, "::1": true, "fd00::1": true,
		"169.254.169.254": false, "fe80::1": false, "0.0.0.0": false, "::": false, "239.1.1.1": false, "ff02::1": false,
		"::ffff:169.254.169.254": false,
	} {
		assert.Equal(t, allowed, ServerAddrAllowed(netip.MustParseAddr(addr)), addr)
	}
}

func TestModelServerEngines(t *testing.T) {
	for engine := range modelServerKinds {
		_, ok := EngineByName(engine)
		assert.True(t, ok, engine)
	}
	caps := Capabilities{Engines: []EngineInfo{{Name: EngineClaude}, {Name: "gemini"}}, Extensions: []string{ExtensionModelServers}}
	assert.True(t, caps.RunsModelServers(EngineClaude))
	assert.False(t, caps.RunsModelServers(EngineCodex), "not on the host")
	assert.False(t, caps.RunsModelServers("gemini"), "no kind")
	caps.Extensions = nil
	assert.False(t, caps.RunsModelServers(EngineClaude), "an older host")
}

func TestModelServerEnv(t *testing.T) {
	const key = "sk-local-secret"
	s := &LeaseModelServer{Name: "home-ollama", Source: "own", URL: "http://gpu.lan:11434", Key: key}

	set, drop := ModelServerEnv(EngineClaude, s, "qwen3:8b", "/home/ann", "/w", false)
	assert.Contains(t, set, "ANTHROPIC_BASE_URL=http://gpu.lan:11434")
	assert.Contains(t, set, "ANTHROPIC_AUTH_TOKEN="+key)
	assert.Contains(t, set, "ANTHROPIC_DEFAULT_SONNET_MODEL=qwen3:8b")
	assert.Contains(t, set, "CLAUDE_CONFIG_DIR=/home/ann/.claude-model-servers")
	assert.Equal(t, []string{"ANTHROPIC_API_KEY"}, drop)
	set, _ = ModelServerEnv(EngineClaude, &LeaseModelServer{URL: s.URL}, "m", "/home/ann", "/w", false)
	assert.Contains(t, set, "ANTHROPIC_AUTH_TOKEN=anorak")

	set, drop = ModelServerEnv(EngineCodex, s, "m", "/home/ann", "/w", false)
	assert.Equal(t, []string{ModelServerKeyEnv + "=" + key}, set)
	assert.Equal(t, []string{ModelServerKeyEnv}, drop)
	assert.Equal(t, map[string]any{"model_provider": "anorak", "model_providers": map[string]any{"anorak": map[string]any{
		"name": "home-ollama", "base_url": "http://gpu.lan:11434/v1", "wire_api": "responses", "env_key": ModelServerKeyEnv,
	}}}, CodexServerConfig(s))
	assert.Equal(t, map[string]any{"model_provider": "anorak", "model_providers": map[string]any{"anorak": map[string]any{
		"name": "", "base_url": "http://gpu.lan:11434/v1", "wire_api": "responses",
	}}}, CodexServerConfig(&LeaseModelServer{URL: s.URL}), "no key, no variable")

	set, _ = ModelServerEnv(EngineOpenCode, s, "qwen3:8b", "/home/ann", "", false)
	assert.Equal(t, ModelServerKeyEnv+"="+key, set[len(set)-1])
	assert.Contains(t, set, "OPENCODE_DISABLE_FREE_MODELS=1")
	content, ok := strings.CutPrefix(set[0], "OPENCODE_CONFIG_CONTENT=")
	require.True(t, ok)
	assert.NotContains(t, content, key)
	var c openCodeConfig
	require.NoError(t, json.Unmarshal([]byte(content), &c))
	assert.Equal(t, map[string]openCodeProvider{"anorak": {
		NPM: "@ai-sdk/openai-compatible", Name: "home-ollama",
		Options: openCodeProviderOptions{BaseURL: "http://gpu.lan:11434/v1", APIKey: "{env:" + ModelServerKeyEnv + "}"},
		Models:  map[string]openCodeModelName{"qwen3:8b": {Name: "qwen3:8b"}},
	}}, c.Provider)
	assert.Equal(t, "deny", effect(c.Policies, "provider.use", "claude-agent", "allow"), "the forced config stays")
	assert.Equal(t, "anorak/qwen3:8b", ModelServerModel(EngineOpenCode, "qwen3:8b"))
	assert.Equal(t, "qwen3:8b", ModelServerModel(EngineCodex, "qwen3:8b"))
}
