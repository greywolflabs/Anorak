// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// watchLauncher readies the launcher to supervise: it becomes a subreaper, so a descendant that left the program's
// group or was orphaned is still its child, gets SIGTERM when its parent (sudo) goes, and sends on stop once the runner
// process goes.
func watchLauncher(runnerPID int, stop chan<- os.Signal) error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(syscall.SIGTERM), 0, 0, 0); err != nil {
		return err
	}
	if os.Getppid() == 1 {
		return errors.New("the launcher's parent is gone")
	}
	return watchRunner(runnerPID, stop)
}

// tree is what a supervised program started: the subreaper's children.
type tree struct{ pgid int }

// startTree starts cmd as attr places it, a process group of its own or a session's, which dies with the launcher.
func startTree(cmd *exec.Cmd, attr *syscall.SysProcAttr) (*tree, error) {
	cmd.SysProcAttr = killedWithLauncher(attr)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &tree{pgid: cmd.Process.Pid}, nil
}

// killedWithLauncher has a program the launcher starts die with it.
func killedWithLauncher(attr *syscall.SysProcAttr) *syscall.SysProcAttr {
	attr.Pdeathsig = syscall.SIGKILL
	return attr
}

func (t *tree) settle(d time.Duration) { reapChildrenFor(d) }

func (t *tree) end() { endDescendants(t.pgid) }

// pids are every process under the launcher, which as a subreaper inherits whatever the program left.
func (t *tree) pids() []int {
	pids, _ := descendants(os.Getpid())
	return pids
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
