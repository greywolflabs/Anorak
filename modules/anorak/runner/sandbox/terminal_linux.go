// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"

	"golang.org/x/sys/unix"
)

var (
	terminalWindowRe = regexp.MustCompile(`^(project|t[1-9][0-9]{0,18})$`)
	// terminalStop bounds the end of a window's processes.
	terminalStop = 30 * time.Second
)

// terminalConf is every tmux setting a person's server has: no user or system config, plugins, hooks or shell
// commands, no renaming or clipboard, and no key that makes a window the host wouldn't know about.
const terminalConf = `set -g exit-empty off
set -g exit-unattached off
set -g destroy-unattached off
set -g update-environment ""
set -g allow-rename off
set -g automatic-rename off
set -g set-clipboard off
set -g set-titles off
set -g mouse off
set -g status-left "#{session_name} "
set -g status-right ""
set -g window-size smallest
set -g remain-on-exit off
set -g history-limit 10000
unbind-key -a -T prefix
unbind-key -a -T root
bind-key -T prefix [ copy-mode
bind-key -T prefix PageUp copy-mode -u
bind-key -T prefix d detach-client
`

// reentry is how a launcher runs the launcher again, as tmux runs a window's: the runner's binary and the arguments
// before the operation, and what the environment must add. The tests run their own binary.
var reentry = func() (argv, env []string, err error) {
	exe, err := os.Executable()
	return []string{exe, "agent-runner", "sandbox"}, nil, err
}

func validTerminalWindow(repo int64, window string) error {
	if repo <= 0 || !terminalWindowRe.MatchString(window) {
		return errors.New("a terminal names a repo and a window, project or t<task>")
	}
	return nil
}

// terminalWorkspace is the folder a window's shell runs in, which must be a real directory of the sandbox.
func (l layout) terminalWorkspace(repo int64, window string) (string, error) {
	if err := validTerminalWindow(repo, window); err != nil {
		return "", err
	}
	dir := l.workspace(repo, agent.WorkspaceProjectFolder, 0)
	if task, ok := strings.CutPrefix(window, "t"); ok {
		n, err := strconv.ParseInt(task, 10, 64)
		if err != nil {
			return "", err
		}
		dir = l.workspace(repo, agent.WorkspaceBuild, n)
	}
	if err := l.realDirs(dir); err != nil {
		return "", err
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%s isn't a folder the host made", dir)
	}
	return dir, nil
}

// terminalEnv is the environment of a terminal's server and shells: the sandbox's, with its git config and no token,
// askpass or anything of the runner's; in ModeAccount the account's own, with its git config and logins. term and
// shell are the window's, empty for the server.
func (l layout) terminalEnv(c *AdminConfig, osUser, term, shell string) []string {
	env := []string{"HOME=" + l.home(), "USER=" + osUser, "LOGNAME=" + osUser, "PATH=" + c.Path, "LANG=C.UTF-8"}
	if !l.account {
		env = append(env, "CLAUDE_CONFIG_DIR="+l.home()+"/.claude", "CODEX_HOME="+l.home()+"/.codex",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+l.gitconfig(), "GIT_LFS_SKIP_SMUDGE=1")
	} else {
		for _, key := range []string{"TMUX", "TMUX_PANE"} { // so a profile that starts tmux sees it runs in one
			if v := os.Getenv(key); v != "" {
				env = append(env, key+"="+v)
			}
		}
	}
	if term != "" {
		env = append(env, "TERM="+term)
	}
	if shell != "" {
		env = append(env, "SHELL="+shell)
	}
	return env
}

func (l layout) terminalDir() string    { return filepath.Join(l.root, "run", "terminal") }
func (l layout) terminalSocket() string { return filepath.Join(l.terminalDir(), "tmux.sock") }

var tmuxVersionRe = regexp.MustCompile(`^tmux (?:next-)?([0-9]+)\.([0-9]+)`)

// checkTmux refuses a tmux older than 3.2, which lacks the flags the terminals use.
func checkTmux(ctx context.Context, tmux string) error {
	out, err := exec.CommandContext(ctx, tmux, "-V").Output() //nolint:forbidigo // the runner imports none of the server's process wrappers
	if err != nil {
		return fmt.Errorf("%s -V: %w", tmux, err)
	}
	m := tmuxVersionRe.FindStringSubmatch(strings.TrimSpace(string(out)))
	if m == nil {
		return fmt.Errorf("%s answered %q, not a tmux version", tmux, out)
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < 3 || major == 3 && minor < 2 {
		return fmt.Errorf("terminals need tmux 3.2 or later, and %s is %s.%s", tmux, m[1], m[2])
	}
	return nil
}

// terminalServer runs the person's tmux server in the foreground, alone: it holds the server lock for as long as it
// runs, so a socket it finds is a dead server's. It writes "ready" once the server takes connections, and ends it,
// with every shell in it, when told to stop, when its parent goes, or when the runner does.
func (l layout) terminalServer(ctx context.Context, c *AdminConfig, osUser string, runnerPID int, stdout io.Writer) error {
	if c.Tmux == "" {
		return errNoTmux
	}
	if runnerPID <= 0 {
		return errors.New("terminal-server needs the runner's process ID")
	}
	dir, sock := l.terminalDir(), l.terminalSocket()
	if len(sock) >= len(unix.RawSockaddrUnix{}.Path) {
		return fmt.Errorf("the terminal socket %s is too long a path", sock)
	}
	if err := l.private(dir); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "server.lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("the person's terminal server runs already: %w", err)
	}
	if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	conf := filepath.Join(dir, "tmux.conf")
	if err := writePrivate(conf, []byte(terminalConf), 0o600); err != nil {
		return err
	}
	if err := checkTmux(ctx, c.Tmux); err != nil {
		return err
	}
	unix.Umask(0o077)
	cmd := exec.Command(c.Tmux, "-D", "-S", sock, "-f", conf)
	cmd.Dir, cmd.Env, cmd.Stderr = l.home(), l.terminalEnv(c, osUser, "", ""), os.Stderr
	// a window's launcher may wait stopGrace for its shell and then end what it left before it confirms
	code, err := superviseWith(cmd, runnerPID, superviseOpts{childGrace: 3 * stopGrace, started: func() {
		go func() {
			for deadline := time.Now().Add(terminalReady); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if conn, err := net.Dial("unix", sock); err == nil {
					_ = conn.Close()
					_, _ = io.WriteString(stdout, "ready\n")
					return
				}
			}
		}()
	}})
	if err != nil {
		return err
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

// noTmuxServer reports whether tmux failed for want of a server: none listening, or no socket at all.
func noTmuxServer(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "no server running") || strings.Contains(err.Error(), "error connecting to"))
}

// tmux runs one tmux command against the person's server, never starting one.
func (l layout) tmux(ctx context.Context, c *AdminConfig, osUser string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, c.Tmux, append([]string{"-S", l.terminalSocket(), "-N"}, args...)...) //nolint:forbidigo // the runner imports none of the server's process wrappers
	cmd.Dir, cmd.Env = l.home(), l.terminalEnv(c, osUser, "", "")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("tmux %s: %w: %s", args[0], err, strings.TrimSpace(errOut.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

// startExecRe finds the execution in a window's start command, at its end where terminal-ensure puts it, so nothing
// earlier in the command, such as the config's path, can pass for it.
var startExecRe = regexp.MustCompile(`(?:^|\s)['"]?--exec['"]?\s+['"]?([0-9a-f]{32})['"]?\s+['"]?--runner-pid['"]?\s+['"]?[0-9]+['"]?$`)

// terminalWindows are the windows of the repo's session, by name, each with its ID, the execution its launcher was
// started for, which tmux keeps from the moment it makes the window, and the launcher's process; none when the
// session doesn't exist.
func (l layout) terminalWindows(ctx context.Context, c *AdminConfig, osUser string, repo int64) (windows map[string][3]string, session bool, err error) {
	name := "r" + strconv.FormatInt(repo, 10)
	gone := func() (bool, error) {
		if _, err := l.tmux(ctx, c, osUser, "has-session", "-t", "="+name); err == nil {
			return false, nil
		}
		if _, serr := l.tmux(ctx, c, osUser, "list-sessions"); serr != nil && !strings.Contains(serr.Error(), "no sessions") {
			return false, serr // no server, rather than no session
		}
		return true, nil
	}
	if g, err := gone(); err != nil {
		return nil, false, err
	} else if g {
		return map[string][3]string{}, false, nil
	}
	out, err := l.tmux(ctx, c, osUser, "list-windows", "-t", "="+name, "-F", "#{window_name}\t#{window_id}\t#{pane_pid}\t#{pane_start_command}")
	if err != nil {
		if g, gerr := gone(); gerr == nil && g { // its last window closed meanwhile
			return map[string][3]string{}, false, nil
		}
		return nil, false, err
	}
	windows = map[string][3]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if f := strings.SplitN(line, "\t", 4); len(f) == 4 {
			startedFor := ""
			if m := startExecRe.FindStringSubmatch(f[3]); m != nil {
				startedFor = m[1]
			}
			windows[f[0]] = [3]string{f[1], startedFor, f[2]}
		}
	}
	return windows, true, nil
}

// terminalExecState is where a window's execution stands: "" when its launcher never linked its lock, or what probeOne
// says.
func (l layout) terminalExecState(execID string) (string, error) {
	path := filepath.Join(l.execDir(), execID+".lock")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	return probeOne(path, execID)
}

// terminalEnsure finds the repo's window running execID, or makes it in the window's folder with its own launcher as
// the shell's supervisor. A window by that name running something else is refused, and an execution that ran and
// ended is reported gone, so the runner makes the next window with a new one.
func (l layout) terminalEnsure(ctx context.Context, c *AdminConfig, configPath, osUser string, person, repo int64, window, execID string, runnerPID int) (*TerminalEnsureResponse, error) {
	if c.Tmux == "" {
		return nil, errNoTmux
	}
	dir, err := l.terminalWorkspace(repo, window)
	if err != nil {
		return nil, err
	}
	if !execIDRe.MatchString(execID) || runnerPID <= 0 {
		return nil, errors.New("terminal-ensure needs an execution and the runner's process ID")
	}
	windows, session, err := l.terminalWindows(ctx, c, osUser, repo)
	if err != nil {
		return nil, err
	}
	if w, ok := windows[window]; ok {
		if w[1] != execID {
			return nil, fmt.Errorf("the window %s runs another execution; close it first", window)
		}
		return &TerminalEnsureResponse{Window: w[0]}, nil
	}
	switch state, err := l.terminalExecState(execID); {
	case err != nil:
		return nil, err
	case state == "running":
		return nil, fmt.Errorf("the window %s is gone but its launcher runs", window)
	case state == "killed":
		return nil, fmt.Errorf("the window %s's launcher was killed before it confirmed its processes gone; the host's admin checks them", window)
	case state == "done":
		if err := os.Remove(filepath.Join(l.execDir(), execID+".lock")); err != nil {
			return nil, err
		}
		return &TerminalEnsureResponse{Gone: true}, nil
	case state == "cancelled":
		return &TerminalEnsureResponse{Gone: true}, nil // its marker stays for good, so no late launcher ever starts it
	}
	argv, env, err := reentry()
	if err != nil {
		return nil, err
	}
	name := "r" + strconv.FormatInt(repo, 10)
	args := []string{"new-window", "-d", "-t", "=" + name + ":", "-n", window}
	if !session {
		args = []string{"new-session", "-d", "-s", name, "-n", window}
	}
	args = append(args, "-c", dir, "-P", "-F", "#{window_id}")
	for _, kv := range env {
		args = append(args, "-e", kv)
	}
	args = append(append(append(args, "--"), argv...), "terminal-window", "--config", configPath, "--user", strconv.FormatInt(person, 10),
		"--repo", strconv.FormatInt(repo, 10), "--window", window, "--exec", execID, "--runner-pid", strconv.Itoa(runnerPID))
	id, err := l.tmux(ctx, c, osUser, args...)
	if err != nil {
		return nil, err
	}
	return &TerminalEnsureResponse{Window: id}, nil
}

// terminalWindow is a window's process: it holds the window's execution, runs the person's shell in the window's
// folder in the foreground of the window's terminal, and, when the shell ends, the window closes, the server or the
// runner goes, ends every process the shell started, detached ones too, which as a subreaper it inherits, and says
// so before it lets the execution go.
func (l layout) terminalWindow(c *AdminConfig, osUser string, repo int64, window, execID string, runnerPID int) error {
	dir, err := l.terminalWorkspace(repo, window)
	if err != nil {
		return err
	}
	if !execIDRe.MatchString(execID) || runnerPID <= 0 {
		return errors.New("terminal-window needs an execution and the runner's process ID")
	}
	stop := stopSignals() // from before the execution is held until it is let go, so a stop never kills it unconfirmed
	defer signal.Stop(stop)
	release, err := l.holdExecution(execID)
	if err != nil {
		return err
	}
	shell := shellOf(osUser)
	cmd := exec.Command(shell, "-i")
	if l.account { // a login shell, so the account's profile sets its PATH and the rest as a login on the host does
		cmd = exec.Command(shell, "-l", "-i")
	}
	cmd.Dir, cmd.Env = dir, l.terminalEnv(c, osUser, os.Getenv("TERM"), shell)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	code, err := superviseWith(cmd, runnerPID, superviseOpts{foreground: true, stop: stop})
	release() // only once every process the shell started is confirmed gone
	if err != nil {
		return err
	}
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

// terminalClose ends the repo's window running execID: its launcher ends the shell and everything it started and says
// so, and only then does the window go. A launcher that never started can't start any more. Without wait it asks once
// and says where the window stands: closing, closed, or its launcher killed before it confirmed its processes gone.
func (l layout) terminalClose(ctx context.Context, c *AdminConfig, osUser string, repo int64, window, execID string, wait bool) (*TerminalCloseResponse, error) {
	if err := validTerminalWindow(repo, window); err != nil { // the folder may be gone already
		return nil, err
	}
	if !execIDRe.MatchString(execID) {
		return nil, errors.New("terminal-close needs an execution")
	}
	var windows map[string][3]string
	if c.Tmux != "" { // without tmux there is no server, and the execution says where the window stands
		var err error
		if windows, _, err = l.terminalWindows(ctx, c, osUser, repo); err != nil && !noTmuxServer(err) {
			return nil, err
		}
	}
	w, open := windows[window]
	if open && w[1] != execID {
		return nil, fmt.Errorf("the window %s runs another execution", window)
	}
	if open {
		if pid, err := strconv.Atoi(w[2]); err == nil && pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
	look := l.terminalExecState
	if wait {
		look = l.waitTerminalExec
	}
	path := filepath.Join(l.execDir(), execID+".lock")
	state, err := look(execID)
	for err == nil && state == "" {
		cancelled, cerr := l.cancel(l.execDir(), path, execID)
		if cerr != nil || cancelled {
			err = cerr
			break // a late launcher finds the execution cancelled and never starts
		}
		state, err = look(execID) // it linked its lock first
	}
	if err != nil {
		return nil, err
	}
	switch state {
	case "running":
		if wait {
			return nil, fmt.Errorf("the window %s's processes didn't end in time", window)
		}
		return &TerminalCloseResponse{}, nil
	case "killed":
		return &TerminalCloseResponse{Killed: true}, nil
	case "done":
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	if open {
		_, _ = l.tmux(ctx, c, osUser, "kill-window", "-t", w[0])
	}
	return &TerminalCloseResponse{Closed: true}, nil // never started, or cancelled for good, keeps its marker
}

// waitTerminalExec waits, within terminalStop, while the window's launcher runs, and says where its execution stands.
func (l layout) waitTerminalExec(execID string) (string, error) {
	state, err := l.terminalExecState(execID)
	for deadline := time.Now().Add(terminalStop); err == nil && state == "running" && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		state, err = l.terminalExecState(execID)
	}
	return state, err
}

// shellOf is replaced in tests, which pick the shell whose profile they write.
var shellOf = loginShell

// loginShell is the shell the person's OS user logs in with, as /etc/passwd has it, when /etc/shells lists it and it
// isn't one that refuses logins, or else /bin/sh.
func loginShell(osUser string) string {
	shell := ""
	if f, err := os.Open("/etc/passwd"); err == nil {
		defer f.Close()
		for s := bufio.NewScanner(f); s.Scan(); {
			if fields := strings.Split(s.Text(), ":"); len(fields) == 7 && fields[0] == osUser {
				shell = fields[6]
				break
			}
		}
	}
	if shell == "" || strings.HasSuffix(shell, "/nologin") || strings.HasSuffix(shell, "/false") {
		return "/bin/sh"
	}
	listed, err := os.ReadFile("/etc/shells")
	if err != nil {
		return "/bin/sh"
	}
	for line := range strings.SplitSeq(string(listed), "\n") {
		if strings.TrimSpace(line) == shell {
			if fi, err := os.Stat(shell); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
				return shell
			}
		}
	}
	return "/bin/sh"
}
