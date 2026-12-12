// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"

	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// bridge is the tools bridge's listener: in a new private folder under the sandbox's own, which it removes after, it
// listens on bridgeSocket for the stub, which only the OS user can reach there, and carries its connections to the
// runner on its standard input and output, as runner.ServeBridge does. Only within's descendants may connect, so the
// OS user's processes of other turns are refused. It ends when the runner closes its input or stops it.
func (l layout) bridge(id string, runnerPID, within int, stdin io.Reader, stdout io.Writer) error {
	switch {
	case runnerPID <= 0:
		return errors.New("bridge needs the runner's process ID")
	case within <= 0:
		return errors.New("bridge needs the engine's process ID")
	case !execIDRe.MatchString(id):
		return errors.New("bridge needs an ID")
	}
	in := bufio.NewReaderSize(stdin, 64*1024)
	line, err := in.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("bridge reads a header line: %w", err)
	}
	var start runner.BridgeStart // the first line: the token never reaches argv or a file
	if err := json.Unmarshal(line, &start); err != nil || len(start.Token) < 32 {
		return errors.New("bridge reads a header line with a token")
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
			fmt.Fprintf(os.Stderr, "remove the tools bridge's folder: %v\n", err) // the next start sweeps it
			return
		}
		_ = os.Remove(dir + ".lock")
	}()
	if err := os.Chdir(dir); err != nil {
		return err
	}
	ln, err := net.Listen("unix", bridgeSocket)
	if err != nil {
		return err
	}
	stop := stopSignals()
	defer signal.Stop(stop)
	if err := watchLauncher(runnerPID, stop); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	return runner.ServeBridge(ctx, ln, start.Token, func(c net.Conn) bool { return descends(c, within) }, in, stdout)
}

// descends reports whether the process at the other end of c is within or one of its descendants, by its parents as
// they are now: one reparented away, as an orphan of a process that ended, is no longer one. Each parent must have
// started no later than its child, so a PID given out again on the way fails it; within itself lives for the turn.
func descends(c net.Conn, within int) bool {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return false
	}
	pid, err := peerPID(uc)
	if err != nil || pid <= 1 {
		return false
	}
	ppid, start, err := parentOf(pid)
	for range 64 {
		switch {
		case pid == within || err == nil && ppid == within:
			return true
		case err != nil || ppid <= 1:
			return false
		}
		var pstart int64
		pid = ppid
		ppid, pstart, err = parentOf(pid)
		if err == nil && pstart > start {
			return false
		}
		start = pstart
	}
	return false
}
