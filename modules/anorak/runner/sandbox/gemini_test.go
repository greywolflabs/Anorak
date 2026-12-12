// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGemini runs Gemini CLI's turns only on a host with its system settings, for a person signed in, in a workspace
// with no .env file of its own, with the turn's admin policy naming the tools bridge's tools; the check answers the same
// from the files alone, and a sign-out removes Gemini CLI's sign-in files.
func TestGemini(t *testing.T) {
	system := t.TempDir()
	t.Setenv(testGeminiDirEnv, system) // the launcher's
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, func(c *AdminConfig) { c.Engines[agent.EngineGemini] = "/bin/sh" })
	assert.True(t, u.EngineLoginsAvailable(), "its sign-in runs it with no arguments")
	home := c.layout(c.Users["2"]).home()
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	run := func() (string, string, error) {
		var stderr bytes.Buffer
		p, err := ws.StartWith(t.Context(), &stderr, runner.StartOptions{Tools: []string{"read_diff"}}, agent.EngineGemini, "-c", `cat "$1"; env`)
		require.NoError(t, err)
		out, err := io.ReadAll(p.Stdout)
		require.NoError(t, err)
		err = p.Wait()
		return string(out), stderr.String(), err
	}
	status := func() string {
		out, err := u.RunEngine(t.Context(), 2, agent.EngineGemini, false)
		require.NoError(t, err)
		return string(out)
	}

	_, _, err := run()
	require.ErrorIs(t, err, runner.ErrNeedsSetup)
	assert.Equal(t, agent.StatusNeedsSetup, status())
	_, err = GeminiSetup()
	require.ErrorContains(t, err, "as root")
	changed, err := writeGeminiSettings(system)
	require.NoError(t, err)
	assert.True(t, changed)
	changed, err = writeGeminiSettings(system)
	require.NoError(t, err)
	assert.False(t, changed, "already there")

	_, _, err = run()
	require.ErrorIs(t, err, runner.ErrLoginRequired)
	assert.Equal(t, agent.StatusSignedOut, status())
	spec, _ := agent.EngineByName(agent.EngineGemini)
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".gemini"), 0o700))
	for _, f := range spec.SignOutFiles {
		require.NoError(t, os.WriteFile(filepath.Join(home, f), []byte("{}"), 0o600))
	}
	assert.Equal(t, agent.StatusSignedIn, status())
	out, _, err := run()
	require.NoError(t, err)
	policy, err := agent.GeminiPolicy([]string{"read_diff"}, false)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, string(policy)), "the turn's own policy: %s", out)
	assert.Contains(t, out, "\nGEMINI_CLI_TRUST_WORKSPACE=true\n")
	assert.Contains(t, out, "\nGEMINI_CLI_HOME="+home+"\n")

	require.NoError(t, os.MkdirAll(filepath.Join(system, "policies"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(system, "policies", "site.toml"), nil, 0o644))
	before, err := os.ReadFile(filepath.Join(system, "settings.json"))
	require.NoError(t, err)
	_, err = writeGeminiSettings(system)
	require.ErrorContains(t, err, "site.toml")
	after, err := os.ReadFile(filepath.Join(system, "settings.json"))
	require.NoError(t, err)
	assert.Equal(t, before, after, "nothing changed")
	assert.Equal(t, agent.StatusNeedsSetup, status(), "it would replace the turn's policy")
	require.NoError(t, os.Remove(filepath.Join(system, "policies", "site.toml")))

	require.NoError(t, os.MkdirAll(filepath.Join(ws.Dir(), ".gemini"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".gemini", ".env"), []byte("GEMINI_MODEL=x\n"), 0o644))
	_, stderr, err := run()
	require.Error(t, err)
	assert.Contains(t, stderr, filepath.Join(ws.Dir(), ".gemini", ".env"))

	a, err := u.OpenEngineLogin(t.Context(), runner.EngineLoginOpen{Person: 2, Engine: agent.EngineGemini, Action: agent.EngineLogout, Rows: 24, Cols: 80})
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
	assert.Contains(t, shown.String(), "Signed out of Gemini CLI.")
	for _, f := range spec.SignOutFiles {
		assert.NoFileExists(t, filepath.Join(home, f))
	}
	assert.Equal(t, agent.StatusSignedOut, status())
}

// TestGeminiEnvFile finds the .env file Gemini CLI would load as it does, and refuses one of the workspace's or a folder
// above it, also through a symlink, but not the person's own.
func TestGeminiEnvFile(t *testing.T) {
	root := t.TempDir()
	home, gemini := filepath.Join(root, "home"), filepath.Join(root, "gemini")
	ws := filepath.Join(home, "work", "ws")
	require.NoError(t, os.MkdirAll(ws, 0o755))
	env := []string{"HOME=" + home, "GEMINI_CLI_HOME=" + gemini}
	write := func(p string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte("X=1\n"), 0o644))
	}

	assert.Empty(t, geminiEnvFile(ws, gemini))
	write(filepath.Join(ws, ".env"))
	assert.Empty(t, geminiEnvFile(ws, gemini), "a plain .env is ignored with Anorak's settings")
	write(filepath.Join(gemini, ".env"))
	assert.Equal(t, filepath.Join(gemini, ".env"), geminiEnvFile(ws, gemini))
	write(filepath.Join(gemini, ".gemini", ".env"))
	assert.Equal(t, filepath.Join(gemini, ".gemini", ".env"), geminiEnvFile(ws, gemini))
	require.NoError(t, geminiEnvRefusal(ws, env))
	write(filepath.Join(home, ".gemini", ".env"))
	assert.Equal(t, filepath.Join(home, ".gemini", ".env"), geminiEnvFile(ws, gemini), "met on the way up")
	require.NoError(t, geminiEnvRefusal(ws, env), "the person's own")

	write(filepath.Join(home, "work", ".gemini", ".env"))
	assert.ErrorContains(t, geminiEnvRefusal(ws, env), filepath.Join(home, "work", ".gemini", ".env"))
	elsewhere := filepath.Join(root, "elsewhere")
	write(filepath.Join(elsewhere, ".env"))
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(ws, ".gemini")))
	assert.ErrorContains(t, geminiEnvRefusal(ws, env), filepath.Join(ws, ".gemini", ".env"))
}
