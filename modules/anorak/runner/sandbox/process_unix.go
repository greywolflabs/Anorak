// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// superviseOpts are what a supervised program needs beyond an engine's.
type superviseOpts struct {
	foreground bool   // the program's group takes the launcher's terminal, its standard input, as the foreground
	started    func() // called once the program started
	// childGrace is how long the processes the launcher inherited get to end by themselves once the program ended, as
	// a terminal's window launchers do when their server goes, before they're killed.
	childGrace time.Duration
	// stop, when set, is the launcher's own channel of stop signals, notified since before it held anything and until
	// it let go of it, which the caller stops.
	stop chan os.Signal
	// grace is how long a stopped program gets to end before it is killed, stopGrace when zero.
	grace time.Duration
	// termTree sends a stop's SIGTERM to every process of the tree, not only the program's group, and gives them the
	// same grace before they're killed.
	termTree bool
	// watch is called once the program started, with its tree, which it may read until superviseWith returns.
	watch func(*tree)
}

// startError is a program that didn't start.
type startError struct{ error }

func (e *startError) Unwrap() error { return e.error }

// cantStart reports whether a program didn't start because it is missing, or isn't one this account may run.
func cantStart(err error) bool {
	_, ok := errors.AsType[*startError](err)
	return ok && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.ENOEXEC))
}

// superviseWith runs cmd in a process group of its own and returns its exit code. It ends cmd, with every process it
// started, when cmd ends, when this launcher is told to stop, when the launcher's parent goes, or when the runner
// process goes, and returns only once it confirmed them gone: each system's tree says how it finds them.
func superviseWith(cmd *exec.Cmd, runnerPID int, opts superviseOpts) (int, error) {
	stop := opts.stop
	if stop == nil {
		stop = stopSignals()
		defer signal.Stop(stop)
	}
	if err := watchLauncher(runnerPID, stop); err != nil {
		return -1, err
	}
	select {
	case <-stop:
		return -1, errors.New("told to stop before the program started")
	default:
	}
	t, err := startTree(cmd, &syscall.SysProcAttr{Setpgid: true, Foreground: opts.foreground})
	if err != nil {
		return -1, &startError{err}
	}
	if opts.started != nil {
		opts.started()
	}
	if opts.watch != nil {
		opts.watch(t)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	childGrace := opts.childGrace
	select {
	case err = <-done:
	case <-stop:
		deadline := time.Now().Add(cmp.Or(opts.grace, stopGrace))
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		if opts.termTree {
			for _, pid := range t.pids() {
				_ = syscall.Kill(pid, syscall.SIGTERM)
			}
		}
		select {
		case err = <-done:
		case <-time.After(time.Until(deadline)):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			err = <-done
		}
		if opts.termTree {
			childGrace = max(childGrace, time.Until(deadline))
		}
	}
	if childGrace > 0 {
		t.settle(childGrace)
	}
	t.end()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode(), nil
	}
	return 0, err
}

// stopSignals is a channel of the signals that tell a launcher to stop.
func stopSignals() chan os.Signal {
	stop := make(chan os.Signal, 4)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	return stop
}

func (l layout) execDir() string { return filepath.Join(l.root, "run", "execs") }

// holdExecution takes the lock that says an execution's programs may still be running, before any starts. The lock
// file appears at its name already locked and saying "running", linked into place, so no probe ever sees it empty or
// unlocked while its launcher lives; a probe that got there first left a "cancelled" marker, and the link fails, so
// the execution never starts. The file is opened close-on-exec, so no program inherits the lock, and it says "done"
// only once release is called, after every descendant is confirmed gone.
func (l layout) holdExecution(id string) (func(), error) {
	dir := l.execDir()
	if err := l.private(dir); err != nil {
		return nil, err
	}
	f, err := l.markerFile(dir, "running "+id, true)
	if err != nil {
		return nil, err
	}
	if err := os.Link(f.Name(), filepath.Join(dir, id+".lock")); err != nil {
		f.Close()
		_ = os.Remove(f.Name())
		return nil, fmt.Errorf("the execution can't start: %w", err)
	}
	_ = os.Remove(f.Name())
	if err := syncDir(dir); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = writeMarker(f, "done "+id)
		_ = f.Close()
	}, nil
}

// markerFile makes a temporary file in dir holding content, synced, and locked when asked.
func (l layout) markerFile(dir, content string, lock bool) (*os.File, error) {
	f, err := os.CreateTemp(dir, ".exec-")
	if err != nil {
		return nil, err
	}
	if lock {
		if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			f.Close()
			_ = os.Remove(f.Name())
			return nil, err
		}
	}
	if err := writeMarker(f, content); err != nil {
		f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

func writeMarker(f *os.File, content string) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	if _, err := f.WriteAt([]byte(content+"\n"), 0); err != nil {
		return err
	}
	return f.Sync()
}

// probe says whether any of the executions may still have programs running, or ended without confirming it, which
// means its launcher was killed. An execution not started yet is cancelled, so it never does: its marker stays for
// good, since nothing bounds how late a launcher may arrive, and only a launch that never happened leaves one. A
// finished one's lock file is removed.
func (l layout) probe(ids []string) (*ProbeResponse, error) {
	dir := l.execDir()
	if err := l.private(dir); err != nil {
		return nil, err
	}
	resp := &ProbeResponse{}
	for _, id := range ids {
		if !execIDRe.MatchString(id) {
			return nil, fmt.Errorf("no execution %q", id)
		}
		path := filepath.Join(dir, id+".lock")
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			cancelled, err := l.cancel(dir, path, id)
			if err != nil {
				return nil, err
			}
			if cancelled {
				continue
			}
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() {
			resp.Killed = true
			continue
		}
		state, err := probeOne(path, id)
		if err != nil {
			return nil, err
		}
		switch state {
		case "running":
			resp.Running = true
		case "killed":
			resp.Killed = true
		case "done":
			if err := os.Remove(path); err != nil {
				return nil, err
			}
		}
	}
	return resp, nil
}

// cancel links a "cancelled" marker into place, unless the launcher linked its lock there first.
func (l layout) cancel(dir, path, id string) (bool, error) {
	f, err := l.markerFile(dir, "cancelled "+id, false)
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := os.Link(f.Name(), path); errors.Is(err, os.ErrExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, syncDir(dir)
}

func probeOne(path, id string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); errors.Is(err, unix.EWOULDBLOCK) {
		return "running", nil
	} else if err != nil {
		return "", err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	switch strings.TrimSpace(string(b)) {
	case "done " + id:
		return "done", nil
	case "cancelled " + id:
		return "cancelled", nil
	}
	return "killed", nil // free, and not done: whatever ran there wasn't confirmed gone
}

// holdMCPLock locks the file at path, made when missing, until unlock: sweepMCP leaves a running program's folder.
func holdMCPLock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// takeMCPLock takes the lock at path when no launcher holds it, free also when there is none.
func takeMCPLock(path string) (release func(), free bool) {
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return func() {}, true
	} else if err != nil {
		return nil, false
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, false
	}
	return func() { _ = f.Close() }, true
}
