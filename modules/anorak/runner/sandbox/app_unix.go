// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"golang.org/x/sys/unix"
)

// appScan is how often app-run looks for the ports its app listens on.
var appScan = time.Second

// appRun is an app's launcher: it holds the app's execution, runs its command in the folder as this account, with the
// sandbox's environment and no git credential, its input closed and its output in the run's file, and follows
// everything it starts. It writes a line when the app started, whenever the ports its tree listens on change, and
// with its status when it ended, then lets the execution go: only once every process it started is confirmed gone.
//
// After the request's line, its input brings proof requests, which it answers with its other lines.
func (l layout) appRun(c *AdminConfig, osUser string, runnerPID int, req *AppRunRequest, in *bufio.Reader, stdout io.Writer) error {
	if runnerPID <= 0 || !execIDRe.MatchString(req.Exec) {
		return errors.New("app-run needs an execution and the runner's process ID")
	}
	dir, err := l.appDir(req)
	if err != nil {
		return err
	}
	program, err := appProgram(c, dir, req.Command[0])
	if err != nil {
		return err
	}
	cmd := exec.Command(program, req.Command[1:]...)
	cmd.Env = l.terminalEnv(c, osUser, "", "") // and no Dir: the app starts where enterAppDir checked it is

	stop := stopSignals() // from before the execution is held until it is let go, so a stop never kills it unconfirmed
	defer signal.Stop(stop)
	release, err := l.holdExecution(req.Exec)
	if err != nil {
		return err
	}
	defer release() // after every deferred close below: only once the app's processes are confirmed gone
	if err := l.private(l.appOutputDir()); err != nil {
		return err
	}
	out, err := createAppOutput(l.appOutputDir(), req.Exec+".log")
	if err != nil {
		return err
	}
	defer out.Close()
	if err := l.enterAppDir(dir); err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd.Stdout, cmd.Stderr = w, w // stdin stays nil: the null device
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(out, r)
		close(copied)
	}()
	var mu sync.Mutex
	say := func(line appLine) {
		b, err := json.Marshal(line)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_, _ = stdout.Write(append(b, '\n')) // one value a line: the module's encoder ends none
	}
	quit, watched := make(chan struct{}), make(chan struct{})
	watching := false
	code, err := superviseWith(cmd, runnerPID, superviseOpts{stop: stop, grace: appStopGrace, termTree: true, watch: func(t *tree) {
		watching = true
		w.Close() // the app's processes hold the write end now
		say(appLine{Type: appLineStarted})
		go serveProofs(in, func(*proofRequest) []int { return t.pids() }, func(a proofAnswer) {
			say(appLine{Type: appLineProof, ID: a.ID, OK: a.OK})
		})
		go func() {
			defer close(watched)
			var last []int
			for tick := time.NewTicker(appScan); ; {
				ports, err := listeningPorts(t.pids(), os.Getuid())
				if err != nil {
					ports = nil // a scan it can't read finds none
				}
				if !slices.Equal(ports, last) {
					last = ports
					say(appLine{Type: appLinePorts, Ports: ports[:min(len(ports), maxAppScanPorts)]})
				}
				select {
				case <-quit:
					tick.Stop()
					return
				case <-tick.C:
				}
			}
		}()
	}})
	w.Close()
	if watching {
		close(quit)
		<-watched
	}
	if err != nil {
		return err
	}
	select { // every writer is gone with the tree; one that escaped it doesn't hold the launcher up
	case <-copied:
	case <-time.After(time.Second):
	}
	status := strconv.Itoa(code)
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		status = unix.SignalName(ws.Signal())
	}
	say(appLine{Type: appLineEnded, Status: status})
	return nil
}

// check refuses a request for anything but a command in a folder inside a build or project folder.
func (r *AppRunRequest) check() error {
	if r.Repo <= 0 || !(r.Kind == agent.WorkspaceBuild && r.Task > 0 || r.Kind == agent.WorkspaceProjectFolder && r.Task == 0) {
		return errAppFolder
	}
	return checkApp(r.Command, r.Dir)
}

func (l layout) appOutputDir() string { return filepath.Join(l.root, "run", "apps") }

// maxAppScanPorts bounds the ports app-run reports, before the runner leaves out reserved ones and keeps
// agent.MaxAppPorts.
const maxAppScanPorts = 64

// appDir is the folder an app runs in: the request's, inside the workspace, a real directory all the way.
func (l layout) appDir(req *AppRunRequest) (string, error) {
	if err := req.check(); err != nil {
		return "", err
	}
	dir := filepath.Join(l.workspace(req.Repo, req.Kind, req.Task), req.Dir)
	if err := l.realDirs(dir); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(l.workspace(req.Repo, req.Kind, req.Task))
	if err != nil {
		return "", err
	}
	defer root.Close()
	if fi, err := root.Stat(req.Dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%s isn't a folder of the workspace", req.Dir)
	}
	return dir, nil
}

// enterAppDir makes the app's folder the launcher's working directory, and checks the kernel's word on where that is,
// so a folder swapped for a link since appDir checked it can't take the app out of the workspace.
func (l layout) enterAppDir(dir string) error {
	rel, err := filepath.Rel(l.root, dir)
	if err != nil {
		return err
	}
	root, err := filepath.EvalSymlinks(l.root) // the admin's, not the person's
	if err != nil {
		return err
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	if wd, err := unix.Getwd(); err != nil || wd != filepath.Join(root, rel) {
		return cmp.Or(err, fmt.Errorf("%s isn't a folder of the workspace", dir))
	}
	return nil
}

// appProgram finds an app's program: a path, relative to its folder, or a name on the config's PATH.
func appProgram(c *AdminConfig, dir, name string) (string, error) {
	if strings.Contains(name, "/") {
		if !filepath.IsAbs(name) {
			name = filepath.Join(dir, name)
		}
		return exec.LookPath(name)
	}
	for _, d := range filepath.SplitList(c.Path) {
		if filepath.IsAbs(d) {
			if p, err := exec.LookPath(filepath.Join(d, name)); err == nil {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%s isn't a program on the agent host's PATH", name)
}

// appForget removes a run's output file and its execution's lock once the run ended.
func (l layout) appForget(execID string) error {
	if !execIDRe.MatchString(execID) {
		return errors.New("app-forget needs an execution")
	}
	if state, err := l.terminalExecState(execID); err != nil || state == "running" {
		return cmp.Or(err, errors.New("the app's launcher still runs"))
	} else if state == "done" {
		if err := removeIn(l.execDir(), execID+".lock"); err != nil {
			return err
		}
	}
	for _, name := range []string{execID + ".log", execID + ".log" + appOutputNext} {
		if err := removeIn(l.appOutputDir(), name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// appOutput writes the last of a run's output, as its file holds it (decision I): read as the account, never through a
// link.
func (l layout) appOutput(execID string, stdout io.Writer) error {
	if !execIDRe.MatchString(execID) {
		return errors.New("app-output needs an execution")
	}
	b, err := readAppOutputIn(l.appOutputDir(), execID+".log", appOutputKeep)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = stdout.Write(b)
	return err
}

// removeIn removes the file name in dir, never outside it.
func removeIn(dir, name string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Remove(name)
}

// terminalPortsScan is how often terminal-server looks for the ports its windows' processes listen on.
var terminalPortsScan = 2 * time.Second

// scanTerminalPorts writes a line whenever the ports its windows' processes listen on change: for each window running
// a launcher, those of everything under it, which, as a subreaper on Linux, holds what its shell detached too.
func (l layout) scanTerminalPorts(ctx context.Context, c *AdminConfig, osUser string, stdout io.Writer) {
	var last []byte
	for tick := time.NewTicker(terminalPortsScan); ; {
		line, err := l.terminalPorts(ctx, c, osUser)
		if err != nil {
			line = &terminalPortsLine{Windows: []TerminalPorts{}} // a scan it can't read finds none
		}
		if b, err := json.Marshal(line); err == nil && !bytes.Equal(b, last) {
			last = b
			if _, err := stdout.Write(append(b, '\n')); err != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			tick.Stop()
			return
		case <-tick.C:
		}
	}
}

// windowPane is a terminal window running a launcher: its repo, its name, the execution its launcher was started for,
// and the launcher's process, under which everything the window runs is.
type windowPane struct {
	repo         int64
	window, exec string
	pid          int
}

func (l layout) windowPanes(ctx context.Context, c *AdminConfig, osUser string) ([]windowPane, error) {
	out, err := l.tmux(ctx, c, osUser, "list-windows", "-a", "-F", "#{session_name}\t#{window_name}\t#{pane_pid}\t#{pane_start_command}")
	if err != nil {
		if noTmuxServer(err) || strings.Contains(err.Error(), "no sessions") {
			return nil, nil
		}
		return nil, err
	}
	var panes []windowPane
	for row := range strings.SplitSeq(out, "\n") {
		f := strings.SplitN(row, "\t", 4)
		if len(f) != 4 {
			continue
		}
		session, ok := strings.CutPrefix(f[0], "r")
		repo, err := strconv.ParseInt(session, 10, 64)
		m := startExecRe.FindStringSubmatch(f[3])
		pid, perr := strconv.Atoi(f[2])
		if !ok || err != nil || repo <= 0 || m == nil || perr != nil || pid <= 1 {
			continue
		}
		panes = append(panes, windowPane{repo: repo, window: f[1], exec: m[1], pid: pid})
	}
	return panes, nil
}

// windowPids are the processes of the window whose launcher was started for exec, nil when there is none.
func (l layout) windowPids(ctx context.Context, c *AdminConfig, osUser, exec string) []int {
	panes, err := l.windowPanes(ctx, c, osUser)
	if err != nil {
		return nil
	}
	for _, p := range panes {
		if p.exec == exec {
			pids, _ := descendants(p.pid)
			return pids
		}
	}
	return nil
}

func (l layout) terminalPorts(ctx context.Context, c *AdminConfig, osUser string) (*terminalPortsLine, error) {
	panes, err := l.windowPanes(ctx, c, osUser)
	if err != nil {
		return nil, err
	}
	line := &terminalPortsLine{Windows: []TerminalPorts{}}
	for _, p := range panes {
		pids, err := descendants(p.pid)
		if err != nil {
			return nil, err
		}
		ports, err := listeningPorts(pids, os.Getuid())
		if err != nil {
			return nil, err
		}
		if len(ports) > 0 {
			line.Windows = append(line.Windows, TerminalPorts{Repo: p.repo, Window: p.window, Exec: p.exec, Ports: ports[:min(len(ports), maxAppScanPorts)]})
		}
	}
	slices.SortFunc(line.Windows, func(a, b TerminalPorts) int {
		return cmp.Or(cmp.Compare(a.Repo, b.Repo), strings.Compare(a.Window, b.Window))
	})
	return line, nil
}

// maxProofs bounds the proofs a launcher looks for at once; the others wait for one to end, until theirs passed.
const maxProofs = 8

// serveProofs answers the runner's proof requests, a line each, maxProofs at once, until its input ends: tree gives
// the processes a request is about, nil when it names none. A line it can't read, or one whose time passed while it
// waited, is answered never, which the runner takes as no.
func serveProofs(in *bufio.Reader, tree func(*proofRequest) []int, answer func(proofAnswer)) {
	slots := make(chan struct{}, maxProofs)
	for {
		line, err := in.ReadSlice('\n')
		if err != nil {
			return // its end, or a line longer than any request
		}
		var req proofRequest
		if len(line) > maxProofLine || json.Unmarshal(line, &req) != nil || req.ID <= 0 {
			continue
		}
		until := proofUntil(&req)
		timer := time.NewTimer(time.Until(until))
		select {
		case slots <- struct{}{}:
			timer.Stop()
			go func() {
				defer func() { <-slots }()
				answer(proofAnswer{ID: req.ID, OK: proveConn(&req, until, tree)}) // one the runner gave up on it drops
			}()
		case <-timer.C:
		}
	}
}

// proofUntil is when a proof stops looking: when the runner said, and at most proofWithin from now.
func proofUntil(req *proofRequest) time.Time {
	until := time.UnixMilli(req.Until)
	if limit := time.Now().Add(proofWithin); limit.Before(until) {
		return limit
	}
	return until
}

// proveConn reports whether, until then, a process of the tree holds the accepted socket of the connection whose app
// side is App and whose other side is Peer, owned by this account, the app's: the app accepted this very connection,
// and the process holding it is still the tree's once found. Anything it can't read proves nothing.
func proveConn(req *proofRequest, until time.Time, tree func(*proofRequest) []int) bool {
	app, err := netip.ParseAddrPort(req.App)
	if err != nil {
		return false
	}
	peer, err := netip.ParseAddrPort(req.Peer)
	if err != nil {
		return false
	}
	app, peer = netip.AddrPortFrom(app.Addr().Unmap(), app.Port()), netip.AddrPortFrom(peer.Addr().Unmap(), peer.Port())
	uid := os.Getuid()
	for ; time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		if pids := tree(req); len(pids) > 0 {
			if pid := heldConn(pids, uid, app, peer); pid > 0 && slices.Contains(tree(req), pid) {
				return time.Now().Before(until) // a scan that ran past it proves nothing
			}
		}
	}
	return false
}

// lockedWriter writes whole lines from several goroutines.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (w *lockedWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.w.Write(b)
}
