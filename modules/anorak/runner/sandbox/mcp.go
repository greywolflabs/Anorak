// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// mcpTimeout bounds an MCP job's program's life, past any claim; a node turn's runs until the turn stops it.
const mcpTimeout = 4 * time.Minute

var (
	mcpEnvName     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	mcpProgramName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]*$`)
)

func (l layout) mcpDir(id string) string { return filepath.Join(l.root, "mcp", id) }

// sweepMCP removes the folders of programs that no longer run, left by a launcher that was killed: a running one's
// launcher holds its lock, beside the folder, for as long as it runs.
func (l layout) sweepMCP() {
	entries, err := os.ReadDir(filepath.Join(l.root, "mcp"))
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !e.IsDir() || !execIDRe.MatchString(e.Name()) || time.Since(info.ModTime()) <= 2*mcpTimeout {
			continue
		}
		dir := filepath.Join(l.root, "mcp", e.Name())
		release, free := takeMCPLock(dir + ".lock")
		if !free {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(os.Stderr, "remove a stale MCP server's folder: %v\n", err)
		}
		_ = os.Remove(dir + ".lock")
		release()
	}
}

// findProgram is the program a command names: an absolute path, or a bare name found on the config's path, never the
// launcher's own PATH.
func (c *AdminConfig) findProgram(command string) (string, error) {
	var candidates []string
	switch {
	case filepath.IsAbs(command) && filepath.Clean(command) == command:
		candidates = []string{command}
	case mcpProgramName.MatchString(command):
		for _, dir := range filepath.SplitList(c.Path) {
			if filepath.IsAbs(dir) {
				candidates = append(candidates, filepath.Join(dir, command))
			}
		}
	default:
		return "", fmt.Errorf("%q is neither a program name nor a clean absolute path", command)
	}
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return p, nil
		}
	}
	if len(candidates) == 1 && filepath.IsAbs(command) {
		return "", fmt.Errorf("%s isn't a program on the agent host", command)
	}
	return "", fmt.Errorf("%s isn't on the agent host's path (%s): install it there, or add its folder to the host config's path", command, c.Path)
}

// mcp runs a program MCP server as the OS user: in a new, empty, private folder under the sandbox's own, which it
// removes after, with the sandbox's base environment and the variables the header sets, its standard input and output
// the runner's. It ends, with whatever it started, after mcpTimeout (an MCP job's) or when the runner stops it or goes.
func (l layout) mcp(c *AdminConfig, osUser, id string, runnerPID int, stdin io.Reader, stdout io.Writer) error {
	switch {
	case runnerPID <= 0:
		return errors.New("mcp needs the runner's process ID")
	case !execIDRe.MatchString(id):
		return errors.New("mcp needs an ID")
	}
	in := bufio.NewReaderSize(stdin, 64*1024)
	line, err := in.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("mcp reads a header line: %w", err)
	}
	var start runner.MCPStart // the first line: secrets never reach argv or a file
	if err := json.Unmarshal(line, &start); err != nil {
		return fmt.Errorf("mcp reads a header line: %w", err)
	}
	program, err := c.findProgram(start.Command)
	if err != nil {
		return err
	}
	for name := range start.Env {
		upper := strings.ToUpper(name)
		if !mcpEnvName.MatchString(name) || strings.HasPrefix(upper, "LD_") || strings.HasPrefix(upper, "DYLD_") {
			return fmt.Errorf("mcp refuses the variable %q", name)
		}
	}
	if err := l.setUp(); err != nil {
		return err
	}
	dir := l.mcpDir(id)
	if err := l.private(filepath.Dir(dir)); err != nil {
		return err
	}
	l.sweepMCP()
	unlock, err := holdMCPLock(dir + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if err := os.Mkdir(dir, 0o700); err != nil { // never one that's there already
		return err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(os.Stderr, "remove the MCP server's folder: %v\n", err) // the next start sweeps it
			return
		}
		_ = os.Remove(dir + ".lock")
	}()
	env := make([]string, 0, len(start.Env)+6)
	for _, k := range slices.Sorted(maps.Keys(start.Env)) {
		env = append(env, k+"="+start.Env[k])
	}
	// after the header's, so the sandbox's own win
	env = append(env, "HOME="+l.home(), "USER="+osUser, "LOGNAME="+osUser, "PATH="+c.Path, "LANG=C.UTF-8", "TMPDIR="+dir)
	cmd := exec.Command(program, start.Args...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, stdout, os.Stderr
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	go func() {
		_, _ = io.Copy(pipe, in)
		_ = pipe.Close()
	}()
	stop := stopSignals()
	defer signal.Stop(stop)
	if !start.Turn {
		timeout := time.AfterFunc(mcpTimeout, func() { stop <- os.Interrupt })
		defer timeout.Stop()
	}
	code, err := superviseWith(cmd, runnerPID, superviseOpts{stop: stop})
	if err != nil {
		return err
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}
