// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"

	"golang.org/x/sys/unix"
)

// engineLoginLimit bounds a sign-in terminal: a device code lasts 15 minutes.
var engineLoginLimit = 15 * time.Minute

// engineLogin runs the engine's own sign-in, or sign-out, as the person's OS user on a pseudo-terminal of rows by cols:
// in their home, with the engine's environment and no git credential, as their turns run the engine, so the sign-in
// lands where those look, and no browser on the host, as its link shows in the terminal. It carries the terminal as
// terminal-attach does, and ends the program when the attachment ends, after engineLoginLimit, when the launcher is
// told to stop or its parent or the runner goes; the launcher is a subreaper, and every process the program started
// ends with it, also one that left its session.
func (l layout) engineLogin(c *AdminConfig, osUser string, runnerPID int, args []string, rows, cols int, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 2 {
		return errors.New("engine-login needs an engine and an action")
	}
	program, argv := c.Engines[args[0]], engineLoginArgs[args[0]][args[1]]
	if program == "" || argv == nil {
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
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(syscall.SIGTERM), 0, 0, 0); err != nil {
		return err
	}
	if os.Getppid() == 1 {
		return errors.New("the launcher's parent is gone")
	}
	if err := watchRunner(runnerPID, stop); err != nil {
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
	master, slave, err := openPTY(uint16(rows), uint16(cols))
	if err != nil {
		return err
	}
	defer master.Close()
	cmd := exec.Command(program, argv...)
	cmd.Dir, cmd.Env = l.home(), append(l.engineEnv(c, osUser, &ExecHeader{}), "TERM=xterm-256color", "BROWSER=true")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Pdeathsig: syscall.SIGKILL}
	err = cmd.Start()
	slave.Close()
	if err != nil {
		return err
	}
	defer endDescendants(cmd.Process.Pid) // once it was reaped: what it left, also outside its group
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
