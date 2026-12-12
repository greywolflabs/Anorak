// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

// geminiSystemDir is agent.GeminiSystemDir, replaced in tests.
var geminiSystemDir = agent.GeminiSystemDir

// rootOnly checks root alone may change the path and every folder above it, as Gemini CLI checks its system settings
// before it reads them; replaced in tests, which can't make root own a file.
var rootOnly = rootOnlyChain

// geminiSetup reports what the host lacks of the setup Gemini CLI runs with: its system settings, which only root may
// change, holding Anorak's, and no system policy, which would replace the turn's.
func geminiSetup() error {
	file := filepath.Join(geminiSystemDir, "settings.json")
	if err := rootOnly(file); err != nil {
		return err
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := agent.GeminiSettingsHeld(content); err != nil {
		return err
	}
	if policies := geminiPolicies(); len(policies) > 0 {
		return fmt.Errorf("%s replaces the policy Anorak gives Gemini CLI", policies[0])
	}
	return nil
}

// geminiPolicies are the system policy files Gemini CLI would read in place of the one it is given.
func geminiPolicies() []string {
	files, _ := filepath.Glob(filepath.Join(geminiSystemDir, "policies", "*.toml")) // the pattern is valid
	return files
}

// hostSetup reports what the host lacks of the setup Anorak runs the engine with, as runner.ErrNeedsSetup.
func hostSetup(engine string) error {
	if engine != agent.EngineGemini {
		return nil
	}
	if err := geminiSetup(); err != nil {
		return fmt.Errorf("%w: %w", runner.ErrNeedsSetup, err)
	}
	return nil
}

// GeminiSetup writes Anorak's system settings for Gemini CLI, which `agent-runner gemini-setup` runs as root, keeping
// what else the file holds, and reports whether it changed it. It refuses a host with a system policy, changing nothing.
// The settings apply to every Gemini CLI on the host, the account's own use of it too.
func GeminiSetup() (bool, error) {
	if os.Geteuid() != 0 {
		return false, errors.New("gemini-setup writes Gemini CLI's system settings, which only root may change: run it as root")
	}
	changed, err := writeGeminiSettings(geminiSystemDir)
	if err != nil {
		return changed, err
	}
	return changed, rootOnly(filepath.Join(geminiSystemDir, "settings.json")) // Gemini CLI skips a file anyone else could change
}

// writeGeminiSettings writes Anorak's system settings into dir's settings.json, readable by everyone, unless they are
// there already.
func writeGeminiSettings(dir string) (bool, error) {
	if policies, _ := filepath.Glob(filepath.Join(dir, "policies", "*.toml")); len(policies) > 0 {
		return false, fmt.Errorf("%s would replace the policy Anorak gives Gemini CLI on each turn: remove it, and run gemini-setup again", policies[0])
	}
	file := filepath.Join(dir, "settings.json")
	old, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	content, err := agent.MergeGeminiSettings(old)
	if err != nil {
		return false, err
	}
	if bytes.Equal(old, content) {
		return false, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	if err := os.Chmod(dir, 0o755); err != nil { // every account's Gemini CLI reads it
		return false, err
	}
	return true, writePrivate(file, content, 0o644)
}

// engineReady refuses to start an engine the host's processor can't run or whose host lacks its setup, or, for one whose sign-in is a file, whose person
// isn't signed in: the program would wait for the sign-in instead.
func engineReady(engine string, env []string) error {
	if err := cpuReady(engine); err != nil {
		return err
	}
	if err := hostSetup(engine); err != nil {
		return err
	}
	e, _ := agent.EngineByName(engine)
	if e.ACP == nil || e.ACP.Status.File == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(engineHome(e, env), e.ACP.Status.File)); err != nil {
		return fmt.Errorf("%w: no %s", runner.ErrLoginRequired, e.ACP.Status.File)
	}
	return nil
}

// fileStatus is how the person stands with an engine whose sign-in is a file: whether it is there, looked at and never
// read, once the host has the engine's setup.
func fileStatus(e agent.Engine, env []string) (string, error) {
	if hostSetup(e.Name) != nil {
		return agent.StatusNeedsSetup, nil
	}
	_, err := os.Stat(filepath.Join(engineHome(e, env), e.ACP.Status.File))
	switch {
	case err == nil:
		return agent.StatusSignedIn, nil
	case errors.Is(err, fs.ErrNotExist):
		return agent.StatusSignedOut, nil
	}
	return "", err
}

// engineHome is the folder the engine's first home variable names in env, else the home.
func engineHome(e agent.Engine, env []string) string {
	if len(e.Homes) > 0 {
		if dir := envValue(env, e.Homes[0].Env); dir != "" {
			return dir
		}
	}
	return envValue(env, "HOME")
}

// envValue is the variable's value in env, the last one set as a program gets it.
func envValue(env []string, key string) string {
	for _, kv := range slices.Backward(env) {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// geminiTurn checks the workspace dir before a Gemini CLI turn, and writes the turn's admin policy into the workspace's
// own folder, answering the arguments that pass it.
func (l layout) geminiTurn(dir string, env []string, h *ExecHeader) ([]string, error) {
	if err := geminiEnvRefusal(dir, env); err != nil {
		return nil, err
	}
	policy, err := agent.GeminiPolicy(h.Tools, h.Node)
	if err != nil {
		return nil, err
	}
	own, err := l.newTurnDir("gemini", dir)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(own, "policy.toml")
	if err := writePrivate(path, policy, 0o600); err != nil {
		return nil, err
	}
	return []string{"--admin-policy", path}, nil
}

// geminiEnvRefusal refuses a workspace dir Gemini CLI would load an .env file for that isn't the person's own, in their
// home or Gemini CLI's: one in the workspace or a folder above it could set any variable Anorak doesn't.
func geminiEnvRefusal(dir string, env []string) error {
	e, _ := agent.EngineByName(agent.EngineGemini)
	home := engineHome(e, env)
	file := geminiEnvFile(dir, home)
	homes := []string{filepath.Clean(envValue(env, "HOME")), filepath.Clean(home)}
	if file != "" && filepath.Base(filepath.Dir(file)) == ".gemini" && !slices.Contains(homes, filepath.Dir(filepath.Dir(file))) {
		return fmt.Errorf("Gemini CLI would load %s, which could set its environment: remove it to run Gemini CLI here", file)
	}
	return nil
}

// geminiEnvFile is the .env file Gemini CLI 0.73.0 loads in a trusted workspace dir with Anorak's system settings, as
// its findEnvFile finds it, empty for none: the first .gemini/.env from dir up, else its home's .env, met on the way or
// after. Its home is GEMINI_CLI_HOME, which it compares as it is.
func geminiEnvFile(dir, home string) string {
	exists := func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if p := filepath.Join(d, ".gemini", ".env"); exists(p) {
			return p
		}
		if p := filepath.Join(d, ".env"); d == home && exists(p) {
			return p
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	for _, p := range []string{filepath.Join(home, ".gemini", ".env"), filepath.Join(home, ".env")} {
		if exists(p) {
			return p
		}
	}
	return ""
}
