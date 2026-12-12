// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// engineLoginLimit bounds a sign-in terminal: a device code lasts 15 minutes.
var engineLoginLimit = 15 * time.Minute

// engineLogin runs the engine's own sign-in, or sign-out, as the person's OS user on a pseudo-terminal of rows by cols:
// in their home, with the engine's environment and no git credential, as their turns run the engine, so the sign-in
// lands where those look, and with BROWSER=true, so an engine that honours it opens no browser on the host, as its link
// shows in the terminal. It carries the terminal as terminal-attach does, and ends the program when the attachment
// ends, after engineLoginLimit, when the launcher is told to stop or its parent or the runner goes; every process the
// program started ends with it, also one that left its session, which a Linux launcher inherits as a subreaper and a
// macOS one follows through the process table.
func (l layout) engineLogin(c *AdminConfig, osUser string, runnerPID int, args []string, rows, cols int, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 2 {
		return errors.New("engine-login needs an engine and an action")
	}
	e, _ := agent.EngineByName(args[0])
	program, argv := c.Engines[args[0]], e.SignArgs(args[1])
	if program == "" || !e.Signs(args[1]) {
		return fmt.Errorf("the sandbox has no %s for engine %q", args[1], args[0])
	}
	if rows < 1 || rows > agent.MaxTerminalSize || cols < 1 || cols > agent.MaxTerminalSize || runnerPID <= 0 {
		return errors.New("engine-login needs a size and the runner's process ID")
	}
	stop := stopSignals()
	defer signal.Stop(stop)
	// frames go to the runner on a pipe: once it's gone, a write fails rather than kill the launcher before it ended
	// what the program left; SIG_IGN would pass on to the program
	broken := make(chan os.Signal, 1)
	signal.Notify(broken, syscall.SIGPIPE)
	defer signal.Stop(broken)
	if err := watchLauncher(runnerPID, stop); err != nil {
		return err
	}
	select {
	case <-stop:
		return errors.New("told to stop before the program started")
	default:
	}
	out, err := pollable(stdout)
	if err != nil {
		return err
	}
	if err := l.setUp(); err != nil { // a home of the sandbox's own, before any workspace made it
		return err
	}
	if err := cpuReady(args[0]); err != nil {
		return err
	}
	env := append(l.engineEnv(c, osUser, &ExecHeader{}), acpEnv(args[0], "", false)...)
	switch {
	case argv == nil && e.ACP != nil && e.ACP.Logout:
		return signOutACP(program, e, env, l.home(), out)
	case argv == nil:
		return signOutFiles(e, env, out)
	}
	master, slave, err := openPTY(uint16(rows), uint16(cols))
	if err != nil {
		return err
	}
	defer master.Close()
	cmd := exec.Command(program, argv...)
	cmd.Dir, cmd.Env = l.home(), slices.Concat(env, []string{"TERM=xterm-256color", "BROWSER=true"})
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	t, err := startTree(cmd, &syscall.SysProcAttr{Setsid: true, Setctty: true})
	slave.Close()
	if err != nil {
		return err
	}
	defer t.end() // once it was reaped: what it left, also outside its group
	limit := time.NewTimer(engineLoginLimit)
	defer limit.Stop()
	return pumpTerminal(cmd, master, out, stdin, stop, limit.C, func(kill bool) {
		sig := syscall.SIGTERM
		if kill {
			sig = syscall.SIGKILL
		}
		_ = syscall.Kill(-cmd.Process.Pid, sig) // its session's group: the program and what it started
	})
}

// signOutFiles signs the person out of an engine with no sign-out of its own by removing its SignOutFiles from the
// engine's home, as the program's own sign-out does, and tells the terminal.
func signOutFiles(e agent.Engine, env []string, out *os.File) error {
	for _, f := range e.SignOutFiles {
		if err := os.Remove(filepath.Join(engineHome(e, env), f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return signedOut(e, out)
}

// signedOut tells the terminal the person is signed out of the engine, and ends it.
func signedOut(e agent.Engine, out *os.File) error {
	for _, f := range []agent.TerminalFrame{
		{Type: agent.TerminalReady},
		{Type: agent.TerminalData, Data: []byte("Signed out of " + e.Display + ".\r\n")},
		{Type: agent.TerminalClosed, Reason: agent.TerminalEnded},
	} {
		if err := agent.WriteTerminalFrame(out, f); err != nil {
			return err
		}
	}
	return nil
}

// signOutTimeout bounds a sign-out over the protocol.
const signOutTimeout = 30 * time.Second

// signOutACP signs the person out of an engine whose sign-out is the protocol's logout: it starts the program in dir
// as a check does, asks it to log out, ends it with what it started, and tells the terminal.
func signOutACP(program string, e agent.Engine, env []string, dir string, out *os.File) error {
	cmd := exec.Command(program, e.ACP.Args...)
	cmd.Dir, cmd.Env = dir, env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	t, err := startTree(cmd, &syscall.SysProcAttr{Setsid: true})
	if err != nil {
		return err
	}
	answer := make(chan error, 1)
	go func() { answer <- acpLogout(stdin, stdout) }()
	select {
	case err = <-answer:
	case <-time.After(signOutTimeout):
		err = errors.New("it didn't answer")
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()
	t.end()
	if err != nil {
		return fmt.Errorf("sign out of %s: %w", e.Display, err)
	}
	return signedOut(e, out)
}

// acpLogout initializes a protocol connection on the program's standard input and output and logs out on it.
func acpLogout(stdin io.Writer, stdout io.Reader) error {
	lines := bufio.NewScanner(stdout)
	lines.Buffer(nil, 1024*1024)
	for id, req := range []struct{ method, params string }{
		{"initialize", `{"protocolVersion":1,"clientCapabilities":{},"clientInfo":{"name":"anorak","version":"1"}}`},
		{"logout", `{}`},
	} {
		if _, err := fmt.Fprintf(stdin, `{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`+"\n", id+1, req.method, req.params); err != nil {
			return err
		}
		for {
			if !lines.Scan() {
				return cmp.Or(lines.Err(), io.ErrUnexpectedEOF)
			}
			var m struct {
				ID    *int `json:"id"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
				Method string `json:"method"`
			}
			if json.Unmarshal(lines.Bytes(), &m) != nil || m.ID == nil || *m.ID != id+1 || m.Method != "" {
				continue // a notification, its own request or a line that isn't the answer
			}
			if m.Error != nil {
				return fmt.Errorf("%s: %s", req.method, m.Error.Message)
			}
			break
		}
	}
	return nil
}
