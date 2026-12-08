// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"

	"golang.org/x/sys/unix"
)

// openPTY opens a pseudo-terminal of rows by cols: its master, non-blocking so that closing it ends a read or write
// in progress, and its slave, which the program the launcher starts takes as its controlling terminal.
func openPTY(rows, cols uint16) (master, slave *os.File, err error) {
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	n, err := unix.IoctlGetUint32(fd, unix.TIOCGPTN)
	if err == nil {
		err = unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0)
	}
	if err == nil {
		err = unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols})
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, nil, err
	}
	master = os.NewFile(uintptr(fd), "ptmx")
	if slave, err = os.OpenFile("/dev/pts/"+strconv.FormatUint(uint64(n), 10), os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0); err != nil {
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}

func resizePTY(master *os.File, rows, cols uint16) error {
	conn, err := master.SyscallConn()
	if err != nil {
		return err
	}
	var ioErr error
	if err := conn.Control(func(fd uintptr) {
		ioErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols})
	}); err != nil {
		return err
	}
	return ioErr
}

// terminalQueueBytes bounds what waits each way of an attachment: one that falls further behind is closed rather than
// drop bytes.
const terminalQueueBytes = 256 * 1024

// byteQueue hands chunks of bytes from one goroutine to another, refusing one that would hold more than its bound.
type byteQueue struct {
	mu     sync.Mutex
	chunks [][]byte
	held   int
	ready  chan struct{} // has a value while chunks may be waiting
}

func newByteQueue() *byteQueue { return &byteQueue{ready: make(chan struct{}, 1)} }

// push queues a copy of p, and reports false, queueing nothing, when it would pass the bound.
func (q *byteQueue) push(p []byte) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.held+len(p) > terminalQueueBytes {
		return false
	}
	q.chunks, q.held = append(q.chunks, append([]byte(nil), p...)), q.held+len(p)
	select {
	case q.ready <- struct{}{}:
	default:
	}
	return true
}

// take returns what waits, all of it, or nothing.
func (q *byteQueue) take() [][]byte {
	q.mu.Lock()
	defer q.mu.Unlock()
	chunks := q.chunks
	q.chunks, q.held = nil, 0
	return chunks
}

// terminalWriteTimeout bounds each frame's write: a side that reads nothing for that long ends the attachment.
var terminalWriteTimeout = 30 * time.Second

// terminalAttach attaches to the repo's window running execID, on a pseudo-terminal of rows by cols it opens: tmux
// attaches on it, as the person's OS user, to a session of the attachment's own holding only that window, and the
// launcher carries its bytes and sizes as terminal frames on its standard input and output, behind bounded queues each
// way. It says ready once tmux drew on the terminal, and closed, last, with why and tmux's exit status, when the
// attachment ends: its input ends, it is told to stop, tmux exits, the window goes, or a side falls behind. Only the
// tmux client and its session end; the window's shell stays.
func (l layout) terminalAttach(ctx context.Context, c *AdminConfig, osUser string, repo int64, window, execID string, rows, cols int, stdin io.Reader, stdout io.Writer) error {
	if c.Tmux == "" {
		return errNoTmux
	}
	if err := validTerminalWindow(repo, window); err != nil {
		return err
	}
	if !execIDRe.MatchString(execID) || rows < 1 || rows > agent.MaxTerminalSize || cols < 1 || cols > agent.MaxTerminalSize {
		return errors.New("terminal-attach needs the window's execution and a size")
	}
	stop := stopSignals()
	defer signal.Stop(stop)
	out, err := pollable(stdout)
	if err != nil {
		return err
	}
	windows, _, err := l.terminalWindows(ctx, c, osUser, repo)
	if err != nil {
		return err
	}
	w, ok := windows[window]
	if !ok || w[1] != execID {
		return fmt.Errorf("no window %s runs that execution", window)
	}
	id, err := newExecID()
	if err != nil {
		return err
	}
	master, slave, err := openPTY(uint16(rows), uint16(cols))
	if err != nil {
		return err
	}
	defer master.Close()
	// attaching to the repo's session would show its current window to every attachment, and a session of one window
	// ends with it, so the client never moves on to another workspace's. The client makes the session itself, attached
	// from the start and gone with it however the launcher ends; the placeholder a session needs before the window is
	// linked in ends by itself, should linking fail.
	session := "a" + id[:16]
	cmd := exec.Command(c.Tmux, "-S", l.terminalSocket(), "-N", "new-session", "-E", "-s", session, "-n", "placeholder", "--", "/bin/sh", "-c", "exec sleep 5",
		";", "set-option", "-t", "="+session+":", "destroy-unattached", "on",
		";", "link-window", "-d", "-s", w[0], "-t", "="+session+":",
		";", "kill-window", "-t", "="+session+":placeholder")
	cmd.Dir, cmd.Env = l.home(), l.terminalEnv(c, osUser, "xterm-256color", "")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Pdeathsig: syscall.SIGKILL}
	err = cmd.Start()
	slave.Close()
	if err != nil {
		return err
	}
	return pumpTerminal(cmd, master, out, stdin, stop, nil, func(kill bool) {
		if kill {
			_ = cmd.Process.Kill()
		} else {
			_ = cmd.Process.Signal(syscall.SIGTERM) // the client detaches; the window stays
		}
	})
}

// pumpTerminal carries the terminal of the program cmd started, whose pseudo-terminal master is, as terminal frames on
// the launcher's standard input and output, out, behind bounded queues each way. It says ready once the program drew on
// the terminal, and closed, last, with why and the program's exit status, when it ends: its input ends, it is told to
// stop, the program exits, limit fires, or a side falls behind. end asks the program to end, and with kill makes it,
// after stopGrace.
func pumpTerminal(cmd *exec.Cmd, master, out *os.File, stdin io.Reader, stop <-chan os.Signal, limit <-chan time.Time, end func(kill bool)) error {
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()

	var writeMu, deadlineMu sync.Mutex
	shutting := false // from then on a write the other side doesn't take within a second gives up
	shortenWrites := func() {
		deadlineMu.Lock()
		defer deadlineMu.Unlock()
		shutting = true
		_ = out.SetWriteDeadline(time.Now().Add(time.Second)) // also for a write already waiting on the other side
	}
	send := func(f agent.TerminalFrame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		deadlineMu.Lock()
		timeout := terminalWriteTimeout
		if shutting {
			timeout = time.Second
		}
		err := out.SetWriteDeadline(time.Now().Add(timeout))
		deadlineMu.Unlock()
		if err != nil {
			return err
		}
		return agent.WriteTerminalFrame(out, f)
	}
	closing := make(chan agent.TerminalCloseReason, 4)
	finish := func(reason agent.TerminalCloseReason) {
		select {
		case closing <- reason:
		default:
		}
	}
	output, input := newByteQueue(), newByteQueue()
	readerDone := make(chan struct{})
	go func() { // the terminal's output, queued; tmux's first drawing says it attached
		defer close(readerDone)
		buf := make([]byte, agent.MaxTerminalData)
		ready := false
		for {
			n, err := master.Read(buf)
			if n > 0 {
				if !ready {
					ready = true
					if send(agent.TerminalFrame{Type: agent.TerminalReady}) != nil {
						finish(agent.TerminalFailed)
						return
					}
				}
				if !output.push(buf[:n]) {
					finish(agent.TerminalOverflow)
					return
				}
			}
			if err != nil {
				finish(agent.TerminalEnded) // the client exited and the terminal hung up
				return
			}
		}
	}()
	quit, writerDone := make(chan struct{}), make(chan struct{})
	writerOK := true
	go func() { // output frames, as the other side reads them, until closed must be the last
		defer close(writerDone)
		for {
			select {
			case <-quit:
				return
			case <-output.ready:
				for _, chunk := range output.take() {
					if send(agent.TerminalFrame{Type: agent.TerminalData, Data: chunk}) != nil {
						writerOK = false
						finish(agent.TerminalFailed)
						return
					}
				}
			}
		}
	}()
	go func() { // input into the terminal, as tmux takes it
		for range input.ready {
			for _, chunk := range input.take() {
				if _, err := master.Write(chunk); err != nil {
					finish(agent.TerminalFailed)
					return
				}
			}
		}
	}()
	go func() { // frames from the other side
		for {
			f, err := agent.ReadTerminalFrame(stdin)
			switch {
			case errors.Is(err, io.EOF):
				finish(agent.TerminalEnded) // detached
				return
			case err != nil:
				finish(agent.TerminalFailed)
				return
			case f.Type == agent.TerminalData:
				if !input.push(f.Data) {
					finish(agent.TerminalOverflow)
					return
				}
			case f.Type == agent.TerminalResize:
				if resizePTY(master, f.Rows, f.Cols) != nil {
					finish(agent.TerminalFailed)
					return
				}
			default:
				finish(agent.TerminalFailed) // only the terminal says ready or closed
				return
			}
		}
	}()

	var reason agent.TerminalCloseReason
	select {
	case reason = <-closing:
	case <-stop:
		reason = agent.TerminalEnded
	case <-exited:
		reason = agent.TerminalEnded
	case <-limit:
		reason = agent.TerminalEnded
	}
	end(false)
	select {
	case <-exited:
	case <-time.After(stopGrace):
		end(true)
		<-exited
	}
	shortenWrites()
	select { // what the terminal still had for the other side, then nothing more from it
	case <-readerDone:
	case <-time.After(time.Second):
		master.Close()
		<-readerDone
	}
	close(quit)
	<-writerDone
	if !writerOK {
		return errors.New("the other side of the attachment stopped reading")
	}
	for _, chunk := range output.take() {
		if err := send(agent.TerminalFrame{Type: agent.TerminalData, Data: chunk}); err != nil {
			return err
		}
	}
	return send(agent.TerminalFrame{Type: agent.TerminalClosed, Reason: reason, Status: int32(cmd.ProcessState.ExitCode())})
}

// pollable is the launcher's standard output made non-blocking, so its writes take deadlines and closing it ends one
// in progress.
func pollable(w io.Writer) (*os.File, error) {
	f, ok := w.(*os.File)
	if !ok {
		return nil, errors.New("the launcher writes terminal frames to a file")
	}
	fd := int(f.Fd())
	if err := unix.SetNonblock(fd, true); err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}
