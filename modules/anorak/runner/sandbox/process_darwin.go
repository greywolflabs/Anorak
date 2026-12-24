// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// XNU's process states, sys/proc.h
const (
	procStopped = 4 // SSTOP
	procZombie  = 5 // SZOMB
)

// treeScan is how often the tracker reads the process table while the program runs, and treeBurst how soon after the
// last read a member's fork may have it read again.
const (
	treeScan  = 250 * time.Millisecond
	treeBurst = 20 * time.Millisecond
)

// watchLauncher sends on stop once the runner process or the launcher's parent goes, as Linux's parent-death signal
// and pidfd do; macOS has neither.
func watchLauncher(runnerPID int, stop chan<- os.Signal) error {
	if os.Getppid() == 1 {
		return errors.New("the launcher's parent is gone")
	}
	return watchRunner(runnerPID, stop)
}

// watchRunner sends on stop once the runner or the launcher's parent exits, or at once when one already has. Both
// started before the launcher, so a process under the PID that started after it holds a PID given out again: the one
// watched is gone. A parent that exits after the last check that it is still the parent exits after the watch began.
func watchRunner(runnerPID int, stop chan<- os.Signal) error {
	self, ok, err := procOf(os.Getpid())
	if err != nil || !ok {
		return cmp.Or(err, errors.New("the launcher isn't in the process table"))
	}
	kq, err := unix.Kqueue()
	if err != nil {
		return err
	}
	gone, pids := false, []int{runnerPID}
	if ppid := os.Getppid(); ppid != runnerPID {
		pids = append(pids, ppid)
	}
	for _, pid := range pids {
		var k unix.Kevent_t
		unix.SetKevent(&k, pid, unix.EVFILT_PROC, unix.EV_ADD)
		k.Fflags = unix.NOTE_EXIT
		if _, err := unix.Kevent(kq, []unix.Kevent_t{k}, nil, nil); errors.Is(err, unix.ESRCH) {
			gone = true
		} else if err != nil {
			unix.Close(kq)
			return err
		}
		p, ok, err := procOf(pid)
		if err != nil {
			unix.Close(kq)
			return err
		}
		gone = gone || !ok || p.start > self.start
	}
	if gone || os.Getppid() == 1 {
		unix.Close(kq)
		stop <- syscall.SIGTERM
		return nil
	}
	go func() {
		defer unix.Close(kq)
		events := make([]unix.Kevent_t, 1)
		for {
			if _, err := unix.Kevent(kq, nil, events, nil); err == nil || !errors.Is(err, unix.EINTR) {
				stop <- syscall.SIGTERM
				return
			}
		}
	}()
	return nil
}

// tree is what a supervised program started, which macOS, without a subreaper, finds by reading the process table:
// see procTree.
type tree struct {
	procs  *procTree
	kq     int // wakes the tracker on a member's fork or exit, and when it's told to stop
	quit   chan struct{}
	done   chan struct{}
	halted sync.Once
	said   map[string]bool       // what end already logged
	seen   atomic.Pointer[[]int] // the members the tracker's last read found, for whoever looks while it runs
}

// startTree starts cmd as attr places it, a process group of its own or a session's, with the supervision's tag, and
// follows what it starts until it is told to settle or end.
func startTree(cmd *exec.Cmd, attr *syscall.SysProcAttr) (*tree, error) {
	self, ok, err := procOf(os.Getpid())
	if err != nil || !ok {
		return nil, cmp.Or(err, errors.New("the launcher isn't in the process table"))
	}
	tag := supervisedEnv + "=" + rand.Text()
	cmd.Env = append(cmd.Environ(), tag)
	cmd.SysProcAttr = attr
	kq, err := unix.Kqueue()
	if err != nil {
		return nil, err
	}
	var wake unix.Kevent_t
	unix.SetKevent(&wake, 0, unix.EVFILT_USER, unix.EV_ADD|unix.EV_CLEAR)
	if _, err := unix.Kevent(kq, []unix.Kevent_t{wake}, nil, nil); err != nil {
		unix.Close(kq)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		unix.Close(kq)
		return nil, err
	}
	pid := cmd.Process.Pid
	t := &tree{
		procs: &procTree{self: self.pid, uid: os.Getuid(), pgid: pid, leader: pid, since: self.start, tag: tag, members: map[int]int64{}, untagged: map[int]int64{}},
		kq:    kq, quit: make(chan struct{}), done: make(chan struct{}), said: map[string]bool{},
	}
	t.watch(pid)
	go t.track()
	return t, nil
}

// killedWithLauncher leaves attr as it is: macOS has no parent-death signal. A program on a pseudo-terminal the
// launcher holds gets its hangup once the launcher dies, and a tree's are ended by its launcher.
func killedWithLauncher(attr *syscall.SysProcAttr) *syscall.SysProcAttr { return attr }

// track reads the table every treeScan, and soon after a member forks, adopting what the program started while their
// parents still live, until halt.
func (t *tree) track() {
	defer close(t.done)
	events := make([]unix.Kevent_t, 16)
	timeout := unix.NsecToTimespec(int64(treeScan))
	for {
		_, _ = unix.Kevent(t.kq, nil, events, &timeout) // whatever woke it, the table says what changed
		select {
		case <-t.quit:
			return
		default:
		}
		procs, err := readTable()
		if err != nil {
			continue // confirms nothing; the next read tries again
		}
		r := t.procs.adopt(procs, readArgs, false)
		pids := make([]int, 0, len(r.members))
		for _, p := range r.members {
			t.watch(p.pid)
			pids = append(pids, p.pid)
		}
		t.seen.Store(&pids)
		time.Sleep(treeBurst)
	}
}

// watch wakes the tracker when pid forks or exits. Watching a PID given out again only wakes it for nothing.
func (t *tree) watch(pid int) {
	var k unix.Kevent_t
	unix.SetKevent(&k, pid, unix.EVFILT_PROC, unix.EV_ADD)
	k.Fflags = unix.NOTE_FORK | unix.NOTE_EXIT
	_, _ = unix.Kevent(t.kq, []unix.Kevent_t{k}, nil, nil) // one already gone is found gone by the next read
}

// halt stops the tracker, so the caller reads the table alone.
func (t *tree) halt() {
	t.halted.Do(func() {
		close(t.quit)
		var wake unix.Kevent_t
		unix.SetKevent(&wake, 0, unix.EVFILT_USER, 0)
		wake.Fflags = unix.NOTE_TRIGGER
		_, _ = unix.Kevent(t.kq, []unix.Kevent_t{wake}, nil, nil)
		<-t.done
		unix.Close(t.kq)
	})
}

// settle waits at most d for the members to end by themselves.
func (t *tree) settle(d time.Duration) {
	t.halt()
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(treeBurst) {
		if procs, err := readTable(); err == nil && len(t.procs.adopt(procs, readArgs, false).members) == 0 {
			return
		}
	}
}

// end freezes every member, with what is left in the program's group, with SIGSTOP until one read shows them all
// stopped and finds nothing new: a stopped process can't fork or exit, so nothing they started can leave the tree after
// it. The group is never signalled as a whole: its leader was reaped, so its PID may be another's. It then kills them, and returns
// once a read shows none alive. Only a member a read just showed stopped is killed, and a stopped process doesn't end
// by itself, so its PID can be given out again before the signal only if something else killed it meanwhile. A read
// that fails confirms nothing, and it never gives up: the execution's lock is let go only after this returns.
func (t *tree) end() {
	t.halt()
	stopped := map[int]int64{} // what it sent SIGSTOP, by PID and start
	wait := 10 * time.Millisecond
	for ; ; time.Sleep(wait) {
		wait = min(2*wait, time.Second)
		procs, err := readTable()
		if err != nil {
			t.say("the process table can't be read: %v", err)
			continue
		}
		for _, p := range procs {
			if start, ok := stopped[p.pid]; ok && start != p.start {
				if p.stopped {
					_ = syscall.Kill(p.pid, syscall.SIGCONT) // a PID given out again before SIGSTOP reached it
				}
				delete(stopped, p.pid)
			}
		}
		r := t.procs.adopt(procs, readArgs, true)
		for _, pid := range r.unread {
			t.say("process %d may be the program's, but its environment can't be read", pid)
		}
		for _, p := range r.members {
			if p.stopped {
				continue
			}
			if err := syscall.Kill(p.pid, syscall.SIGSTOP); err == nil {
				stopped[p.pid] = p.start
			} else if !errors.Is(err, syscall.ESRCH) {
				t.say("process %d, which the program started, can't be ended: %v", p.pid, err)
			}
		}
		if !r.frozen || r.added || len(r.unread) > 0 {
			continue
		}
		if len(r.members) == 0 {
			return
		}
		for _, p := range r.members {
			if err := syscall.Kill(p.pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.say("process %d, which the program started, can't be ended: %v", p.pid, err)
			}
		}
		for {
			if pid, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); pid <= 0 || err != nil {
				break
			}
		}
		wait = 10 * time.Millisecond
	}
}

// say writes a reason the launcher is still waiting to the runner's log, once.
func (t *tree) say(format string, args ...any) {
	if msg := fmt.Sprintf(format, args...); !t.said[msg] {
		t.said[msg] = true
		fmt.Fprintln(os.Stderr, "waiting for the program's processes to end: "+msg)
	}
}

// readTable reads every process in the system: one that ends while it reads is left out by the kernel.
func readTable() ([]procInfo, error) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	procs := make([]procInfo, len(kps))
	for i := range kps {
		procs[i] = procInfoOf(&kps[i])
	}
	return procs, nil
}

// procOf reads the process pid, and says whether there is one alive.
func procOf(pid int) (procInfo, bool, error) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.pid", pid)
	if err != nil || len(kps) == 0 {
		return procInfo{}, false, err
	}
	p := procInfoOf(&kps[0])
	return p, !p.zombie, nil
}

func procInfoOf(k *unix.KinfoProc) procInfo {
	return procInfo{
		pid: int(k.Proc.P_pid), ppid: int(k.Eproc.Ppid), pgid: int(k.Eproc.Pgid), uid: int(k.Eproc.Ucred.Uid),
		start:   k.Proc.P_starttime.Sec*1_000_000 + int64(k.Proc.P_starttime.Usec),
		stopped: k.Proc.P_stat == procStopped, zombie: k.Proc.P_stat == procZombie,
	}
}

// readArgs reads a process's arguments and environment, which XNU gives for a process of the reader's own user.
func readArgs(pid int) ([]byte, error) { return unix.SysctlRaw("kern.procargs2", pid) }

// pids are the tree's members as the tracker last found them.
func (t *tree) pids() []int {
	if p := t.seen.Load(); p != nil {
		return *p
	}
	return nil
}
