// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// cpuInfo is where a Linux host lists its processor's features, replaced in tests.
var cpuInfo = "/proc/cpuinfo"

// antigravityStale is how long nothing changed in a turn's settings folder, where Antigravity CLI keeps its log while
// it runs, before the next turn takes it for one a launcher that didn't finish left behind, and removes it.
const antigravityStale = 7 * 24 * time.Hour

// cpuReady refuses an engine whose program the host's processor can't run, before it dies at start: Antigravity CLI
// is built for processors with PCLMUL, which some virtual machines' CPU types don't pass on.
func cpuReady(engine string) error {
	if engine != agent.EngineAntigravity || runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return nil
	}
	info, err := os.ReadFile(cpuInfo)
	if err != nil || hasPCLMUL(info) {
		return nil // what can't be read the program finds out for itself
	}
	return fmt.Errorf("%w: Antigravity CLI needs PCLMUL, which this host's processor lacks", runner.ErrUnsupportedCPU)
}

// hasPCLMUL reports whether a /proc/cpuinfo flags line lists PCLMUL.
func hasPCLMUL(info []byte) bool {
	for line := range bytes.Lines(info) {
		if name, flags, ok := strings.Cut(string(line), ":"); ok && strings.TrimSpace(name) == "flags" {
			return slices.Contains(strings.Fields(flags), "pclmulqdq")
		}
	}
	return false
}

// antigravityTurn checks the workspace dir before an Antigravity CLI turn and gives the turn its own settings folder
// and, in a node or read-only turn, its own agent, answering the arguments that pass them and what removes them once
// the program ended.
func (l layout) antigravityTurn(dir string, env []string, h *ExecHeader) ([]string, func(), error) {
	if err := antigravityRefusal(dir); err != nil {
		return nil, nil, err
	}
	home := envValue(env, "HOME")
	if err := antigravityBridgeName(home); err != nil {
		return nil, nil, err
	}
	id := make([]byte, 8)
	if _, err := rand.Read(id); err != nil {
		return nil, nil, err
	}
	name := "anorak-" + hex.EncodeToString(id)
	cliDirs, agents := filepath.Join(home, ".gemini", "antigravity-cli"), filepath.Join(home, ".gemini", "config", "agents")
	sweepAntigravity(cliDirs, agents)
	own := filepath.Join(cliDirs, name)
	if err := os.MkdirAll(cliDirs, 0o700); err != nil {
		return nil, nil, err
	}
	if err := os.Mkdir(own, 0o700); err != nil {
		return nil, nil, err
	}
	var agentFile string
	done := func() {
		_ = os.RemoveAll(own)
		if agentFile != "" {
			_ = os.Remove(agentFile)
		}
	}
	if err := writePrivate(filepath.Join(own, "settings.json"), agent.AntigravitySettings(), 0o600); err != nil {
		done()
		return nil, nil, err
	}
	args := []string{"--cli_dir_name", name}
	if h.Node || h.ReadOnly {
		content, err := agent.AntigravityAgent(name, h.Node)
		if err == nil {
			err = os.MkdirAll(agents, 0o700)
		}
		if err == nil {
			agentFile = filepath.Join(agents, name+".md")
			err = writePrivate(agentFile, content, 0o600)
		}
		if err != nil {
			done()
			return nil, nil, err
		}
		args = append(args, "--agent", name)
	}
	return args, done, nil
}

// antigravityRefusal refuses a workspace dir whose repository would have Antigravity CLI run its code before anything
// asks: any entry at one of the paths it reads hooks, plugins or MCP servers from, whatever it is.
func antigravityRefusal(dir string) error {
	for _, p := range agent.AntigravityRefused {
		if _, err := os.Lstat(filepath.Join(dir, p)); err == nil {
			return fmt.Errorf("this repository has Antigravity's %s, which would run its code before anything asks: remove it to run Antigravity here, or pick another agent", p)
		}
	}
	return nil
}

// antigravityBridgeName refuses a turn when the person's own Antigravity CLI config names an MCP server as the tools
// bridge is named: that one would keep the name and the bridge would get another, so a call of Anorak's tools by name
// could reach it, unasked (see agent.ACP.BridgeAsks).
func antigravityBridgeName(home string) error {
	config := filepath.Join(home, ".gemini", "config")
	files := []string{filepath.Join(config, "mcp_config.json")}
	plugins, _ := filepath.Glob(filepath.Join(config, "plugins", "*", "mcp_config.json")) // the pattern is valid
	for _, f := range append(files, plugins...) {
		content, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) || err == nil && len(bytes.TrimSpace(content)) == 0 { // an empty one names none
			continue
		}
		var servers struct {
			MCPServers map[string]json.Value `json:"mcpServers"`
		}
		if err == nil {
			err = json.Unmarshal(content, &servers)
		}
		if err != nil {
			return fmt.Errorf("read %s, to check it names no MCP server %q: %w", f, runner.BridgeServerName, err)
		}
		if _, ok := servers.MCPServers[runner.BridgeServerName]; ok {
			return fmt.Errorf("%s names an MCP server %q, the name of Anorak's tools: rename it to run Antigravity", f, runner.BridgeServerName)
		}
	}
	return nil
}

// sweepAntigravity removes the turns' settings folders in cliDirs that a launcher left behind, and their agents in
// agents once their folder is gone.
func sweepAntigravity(cliDirs, agents string) {
	if entries, err := os.ReadDir(cliDirs); err == nil {
		for _, e := range entries {
			dir := filepath.Join(cliDirs, e.Name())
			if e.IsDir() && agent.AntigravityTurnRe.MatchString(e.Name()) && time.Since(newest(dir)) > antigravityStale {
				_ = os.RemoveAll(dir)
			}
		}
	}
	entries, err := os.ReadDir(agents)
	if err != nil {
		return
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".md")
		if !ok || !agent.AntigravityTurnRe.MatchString(name) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(cliDirs, name)); errors.Is(err, fs.ErrNotExist) {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour { // not one a turn is writing now
				_ = os.Remove(filepath.Join(agents, e.Name()))
			}
		}
	}
}

// newest is when anything in dir last changed.
func newest(dir string) time.Time {
	var last time.Time
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil {
			if info, err := d.Info(); err == nil && info.ModTime().After(last) {
				last = info.ModTime()
			}
		}
		return nil
	})
	return last
}
