// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAntigravity gives each Antigravity CLI turn its own settings and, in a read-only turn, its own agent, both gone
// once the program ended; it refuses a processor without PCLMUL, a repository with its hooks and a person's own MCP
// server holding the bridge's name.
func TestAntigravity(t *testing.T) {
	cpu := filepath.Join(t.TempDir(), "cpuinfo")
	require.NoError(t, os.WriteFile(cpu, []byte("processor\t: 0\nflags\t\t: fpu sse2 avx\n"), 0o644))
	t.Setenv(testCPUInfoEnv, cpu) // the launcher's
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, func(c *AdminConfig) { c.Engines[agent.EngineAntigravity] = "/bin/sh" })
	home := c.layout(c.Users["2"]).home()
	build, _ := prepare(t, u, lease(cloneURL, base, true))
	run := func(ws *workspace) (string, string, error) {
		var stderr bytes.Buffer
		p, err := ws.StartWith(t.Context(), &stderr, runner.StartOptions{}, agent.EngineAntigravity, "-c",
			`d="$HOME/.gemini/antigravity-cli/$1"; ls -l "$d/settings.json" | cut -c1-10; cat "$d/settings.json"; [ "$2" != --agent ] || cat "$HOME/.gemini/config/agents/$3.md"; env`)
		require.NoError(t, err)
		out, err := io.ReadAll(p.Stdout)
		require.NoError(t, err)
		err = p.Wait()
		return string(out), stderr.String(), err
	}
	left := func() []string {
		var names []string
		for _, dir := range []string{filepath.Join(home, ".gemini", "antigravity-cli"), filepath.Join(home, ".gemini", "config", "agents")} {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				names = append(names, e.Name())
			}
		}
		return names
	}

	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		_, _, err := run(build)
		require.ErrorIs(t, err, runner.ErrUnsupportedCPU)
		_, err = u.RunEngine(t.Context(), 2, agent.EngineAntigravity, false, "--version")
		require.ErrorIs(t, err, runner.ErrUnsupportedCPU)
	}
	require.NoError(t, os.WriteFile(cpu, []byte("flags\t\t: fpu pclmulqdq sse2\n"), 0o644))

	out, _, err := run(build)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, "-rw-------\n"+string(agent.AntigravitySettings())), out)
	assert.NotContains(t, out, "mainAgent", "a build turn runs Antigravity's own agent")
	assert.Contains(t, out, "\nAGY_CLI_DISABLE_AUTO_UPDATE=true\n")
	assert.Empty(t, left(), "the turn's settings go with it")

	planLease := lease(cloneURL, base, false)
	planLease.Task = 2
	plan, _ := prepare(t, u, planLease)
	out, _, err = run(plan)
	require.NoError(t, err)
	assert.Contains(t, out, "tools:\n  - read_file\n")
	assert.Empty(t, left(), "the turn's agent goes with it")

	config := filepath.Join(home, ".gemini", "config")
	require.NoError(t, os.MkdirAll(config, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(config, "mcp_config.json"), []byte(`{"mcpServers": {"anorak": {"command": "x"}}}`), 0o600))
	_, stderr, err := run(build)
	require.Error(t, err)
	assert.Contains(t, stderr, "mcp_config.json")
	require.NoError(t, os.Remove(filepath.Join(config, "mcp_config.json")))

	require.NoError(t, os.MkdirAll(filepath.Join(build.Dir(), ".agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(build.Dir(), ".agents", "hooks.json"), []byte("{}"), 0o644))
	_, stderr, err = run(build)
	require.Error(t, err)
	assert.Contains(t, stderr, ".agents/hooks.json")
	assert.Empty(t, left())
}

// TestAntigravitySignOut signs out with the protocol's logout, answered by a stand-in for the program that then waits,
// which the launcher ends.
func TestAntigravitySignOut(t *testing.T) {
	program := filepath.Join(t.TempDir(), "agy")
	require.NoError(t, os.WriteFile(program, []byte(`#!/bin/sh
[ "$1" = acp ] || exit 2
read -r l
echo '{"jsonrpc":"2.0","method":"session/update","params":{}}'
echo '{"jsonrpc":"2.0","id":1,"result":{}}'
read -r l
echo "$l" > "$HOME/logout.req"
echo '{"jsonrpc":"2.0","id":2,"result":{}}'
sleep 60
`), 0o755))
	cpu := filepath.Join(t.TempDir(), "cpuinfo")
	require.NoError(t, os.WriteFile(cpu, []byte("flags\t\t: pclmulqdq\n"), 0o644))
	t.Setenv(testCPUInfoEnv, cpu)
	u, c := testSandbox(t, func(c *AdminConfig) { c.Engines[agent.EngineAntigravity] = program })
	start := time.Now()
	a, err := u.OpenEngineLogin(t.Context(), runner.EngineLoginOpen{Person: 2, Engine: agent.EngineAntigravity, Action: agent.EngineLogout, Rows: 24, Cols: 80})
	require.NoError(t, err)
	defer a.Close()
	var shown strings.Builder
	for {
		f, err := a.Receive()
		require.NoError(t, err)
		shown.Write(f.Data)
		if f.Type == agent.TerminalClosed {
			break
		}
	}
	assert.Contains(t, shown.String(), "Signed out of Antigravity.")
	assert.Less(t, time.Since(start), 30*time.Second, "ended, not waited for")
	req, err := os.ReadFile(filepath.Join(c.layout(c.Users["2"]).home(), "logout.req"))
	require.NoError(t, err)
	assert.Contains(t, string(req), `"method":"logout"`)
}

func TestAntigravityRefusal(t *testing.T) {
	for _, p := range agent.AntigravityRefused {
		for _, kind := range []string{"file", "folder", "symlink"} {
			dir := t.TempDir()
			target := filepath.Join(dir, p)
			require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
			switch kind {
			case "file":
				require.NoError(t, os.WriteFile(target, nil, 0o644))
			case "folder":
				require.NoError(t, os.Mkdir(target, 0o755))
			case "symlink":
				require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), target))
			}
			assert.ErrorContains(t, antigravityRefusal(dir), p, "%s as a %s", p, kind)
		}
	}
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents", "rules"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".agents", "skills"), 0o755))
	assert.NoError(t, antigravityRefusal(dir), "rules and skills run nothing by themselves")
}

func TestAntigravityBridgeName(t *testing.T) {
	home := t.TempDir()
	config := filepath.Join(home, ".gemini", "config")
	require.NoError(t, antigravityBridgeName(home), "no config")
	require.NoError(t, os.MkdirAll(config, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(config, "mcp_config.json"), []byte("\n"), 0o600))
	require.NoError(t, antigravityBridgeName(home), "an empty config")
	require.NoError(t, os.MkdirAll(filepath.Join(config, "plugins", "p"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(config, "mcp_config.json"), []byte(`{"mcpServers": {"mine": {}}}`), 0o600))
	require.NoError(t, antigravityBridgeName(home))
	require.NoError(t, os.WriteFile(filepath.Join(config, "plugins", "p", "mcp_config.json"), []byte(`{"mcpServers": {"anorak": {}}}`), 0o600))
	assert.ErrorContains(t, antigravityBridgeName(home), filepath.Join("plugins", "p", "mcp_config.json"))
	require.NoError(t, os.WriteFile(filepath.Join(config, "plugins", "p", "mcp_config.json"), []byte(`{`), 0o600))
	assert.Error(t, antigravityBridgeName(home), "one it can't read could name it")
}

func TestHasPCLMUL(t *testing.T) {
	assert.True(t, hasPCLMUL([]byte("vendor_id\t: x\nflags\t\t: fpu pclmulqdq sse2\n")))
	assert.True(t, hasPCLMUL([]byte("flags\t\t: fpu pclmulqdq")))
	assert.False(t, hasPCLMUL([]byte("flags\t\t: fpu pclmulqdqx sse2\nbugs\t: pclmulqdq\n")))
}

func TestSweepAntigravity(t *testing.T) {
	cliDirs, agents := t.TempDir(), t.TempDir()
	old, busy, fresh, other := "anorak-0123456789abcdef", "anorak-1111111111111111", "anorak-fedcba9876543210", "anorak-mine"
	past := time.Now().Add(-2 * antigravityStale)
	for _, n := range []string{old, busy, fresh, other} {
		require.NoError(t, os.Mkdir(filepath.Join(cliDirs, n), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(agents, n+".md"), nil, 0o600))
		require.NoError(t, os.Chtimes(filepath.Join(agents, n+".md"), past, past))
	}
	require.NoError(t, os.WriteFile(filepath.Join(cliDirs, busy, "log"), nil, 0o600)) // its program still writes there
	for _, p := range []string{old, busy, other} {
		require.NoError(t, os.Chtimes(filepath.Join(cliDirs, p), past, past))
	}
	sweepAntigravity(cliDirs, agents)
	assert.NoDirExists(t, filepath.Join(cliDirs, old))
	assert.NoFileExists(t, filepath.Join(agents, old+".md"), "its folder is gone")
	for _, n := range []string{busy, fresh} {
		assert.DirExists(t, filepath.Join(cliDirs, n))
		assert.FileExists(t, filepath.Join(agents, n+".md"), "its folder is still there")
	}
	assert.DirExists(t, filepath.Join(cliDirs, other), "not a turn's")
}
