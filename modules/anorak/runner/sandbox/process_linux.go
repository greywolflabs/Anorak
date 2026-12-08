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
	"path/filepath"
	"strconv"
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
}

// superviseWith runs cmd in a process group of its own and returns its exit code. It ends cmd, with every process it
// started, when cmd ends, when this launcher is told to stop, when the launcher's parent (sudo) goes, or when the
// runner process goes. The launcher is a subreaper, so a descendant that left the group or was orphaned is still its
// child, and is ended too.
func superviseWith(cmd *exec.Cmd, runnerPID int, opts superviseOpts) (int, error) {
	stop := opts.stop
	if stop == nil {
		stop = stopSignals()
		defer signal.Stop(stop)
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return -1, err
	}
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(syscall.SIGTERM), 0, 0, 0); err != nil {
		return -1, err
	}
	if os.Getppid() == 1 {
		return -1, errors.New("the launcher's parent is gone")
	}
	if err := watchRunner(runnerPID, stop); err != nil {
		return -1, err
	}
	select {
	case <-stop:
		return -1, errors.New("told to stop before the program started")
	default:
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL, Foreground: opts.foreground}
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	if opts.started != nil {
		opts.started()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-stop:
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case err = <-done:
		case <-time.After(stopGrace):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			err = <-done
		}
	}
	if opts.childGrace > 0 {
		reapChildrenFor(opts.childGrace)
	}
	endDescendants(cmd.Process.Pid)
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

// watchRunner sends on stop once the runner process is gone, or at once when it already is.
func watchRunner(pid int, stop chan<- os.Signal) error {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		stop <- syscall.SIGTERM
		return nil
	}
	if err != nil {
		return err
	}
	go func() {
		defer unix.Close(fd)
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		for {
			if _, err := unix.Poll(fds, -1); err == nil || !errors.Is(err, unix.EINTR) {
				stop <- syscall.SIGTERM
				return
			}
		}
	}()
	return nil
}

// endDescendants kills what is left of the child's group, then every child this subreaper adopted, reaping them as it
// goes, until it has confirmed none is left. It never gives up: the launcher's lock on its execution, which says the
// workspace is still in use, is let go only after this returns, and a /proc it can't read confirms nothing.
func endDescendants(pgid int) {
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
	wait := 10 * time.Millisecond
	for {
		children, err := childrenOf(os.Getpid())
		for _, pid := range children {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		for {
			if pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); pid <= 0 || err != nil {
				break
			}
		}
		if err == nil && len(children) == 0 {
			return
		}
		time.Sleep(wait)
		wait = min(2*wait, time.Second)
	}
}

// reapChildrenFor reaps the launcher's children as they end, for at most d, and returns once none is left.
func reapChildrenFor(d time.Duration) {
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for {
			if pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); pid <= 0 || err != nil {
				break
			}
		}
		if children, err := childrenOf(os.Getpid()); err == nil && len(children) == 0 {
			return
		}
	}
}

// childrenOf lists the processes whose parent is pid. A process that exits while it reads is skipped; anything else
// it can't read is an error, since it can't confirm what isn't there.
func childrenOf(pid int) ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var children []int
	for _, e := range entries {
		child, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// the command name is in parentheses and may hold spaces; the parent is the second field after it
		s := string(stat)
		fields := strings.Fields(s[strings.LastIndexByte(s, ')')+1:])
		if len(fields) > 1 && fields[1] == strconv.Itoa(pid) {
			children = append(children, child)
		}
	}
	return children, nil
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
