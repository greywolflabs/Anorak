// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// findTmux is tmux 3.2 or later, or "" where there is none, unless ANORAK_TERMINAL_TEST_REQUIRED says there must be,
// as in CI.
func findTmux(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("tmux")
	if err == nil {
		err = checkTmux(t.Context(), path)
	}
	if err != nil {
		require.Empty(t, os.Getenv("ANORAK_TERMINAL_TEST_REQUIRED"), "the terminal tests need tmux 3.2 or later here: %v", err)
		return ""
	}
	return path
}

// tmuxForTest is findTmux, skipping the test where there is none.
func tmuxForTest(t *testing.T) string {
	t.Helper()
	path := findTmux(t)
	if path == "" {
		t.Skip("needs tmux 3.2 or later")
	}
	return path
}

// TestTerminalSocketLength refuses a sandbox whose tmux socket path this system can't take, saying what to shorten.
func TestTerminalSocketLength(t *testing.T) {
	limit := len(unix.RawSockaddrUnix{}.Path) // 108 bytes on Linux, 104 on macOS, with the NUL
	l := layout{root: "/" + strings.Repeat("r", limit)}
	err := l.terminalServer(t.Context(), &AdminConfig{Tmux: "/usr/bin/tmux"}, "nobody", os.Getpid(), bufio.NewReader(strings.NewReader("")), io.Discard)
	require.ErrorContains(t, err, fmt.Sprintf("this system takes under %d: give the account a shorter home", limit))
}

// TestTerminalWindows starts a person's terminal server, makes a workspace's window once however often it's asked,
// ends it with every process its shell started, detached ones too, and makes the next with a new execution; stopping
// the host's terminals ends the server and its shells, each launcher confirming its processes gone.
func TestTerminalWindows(t *testing.T) {
	tmux := tmuxForTest(t)
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, func(c *AdminConfig) { c.Tmux = tmux })
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	l, osUser := c.layout(c.Users["2"]), c.Users["2"]
	tmuxOut := func(args ...string) string {
		out, err := l.tmux(t.Context(), c, osUser, args...)
		require.NoError(t, err)
		return out
	}
	recorded := func() *TerminalWindow {
		rec, _, err := u.records.load(ws.key)
		require.NoError(t, err)
		return rec.Terminal
	}
	holding := func() {
		require.Eventually(t, func() bool {
			state, err := l.terminalExecState(recorded().Exec)
			return err == nil && state == "running"
		}, 10*time.Second, 20*time.Millisecond, "the window's launcher holds its execution")
	}
	_, err := u.EnsureTerminalWindow(t.Context(), ws.key)
	require.ErrorContains(t, err, "terminals are stopped")
	u.StartTerminals(t.Context())
	defer u.StopTerminals()

	window, err := u.EnsureTerminalWindow(t.Context(), ws.key)
	require.NoError(t, err)
	holding()
	pid := tmuxOut("display-message", "-p", "-t", window, "#{pane_pid}")
	again, err := u.EnsureTerminalWindow(t.Context(), ws.key)
	require.NoError(t, err)
	assert.Equal(t, window, again)
	assert.Equal(t, pid, tmuxOut("display-message", "-p", "-t", window, "#{pane_pid}"), "the same shell")

	// a child, one in a session of its own, one ignoring hangups, and one whose parent exited at once
	secs := 7000000 + os.Getpid()%100000*10
	kinds := []string{"", setsidCommand + " ", "nohup ", "("}
	cmd := ""
	for i, kind := range kinds {
		line := fmt.Sprintf("%ssleep %d >/dev/null 2>&1 &", kind, secs+i)
		if kind == "(" {
			line = fmt.Sprintf("(sleep %d >/dev/null 2>&1 &)", secs+i)
		}
		cmd += line + " "
	}
	tmuxOut("send-keys", "-t", window, cmd, "Enter")
	for i := range kinds {
		require.Eventually(t, func() bool { return running(t, "sleep", strconv.Itoa(secs+i)) == 1 }, 10*time.Second, 20*time.Millisecond)
	}
	require.NoError(t, u.CloseTerminalWindow(t.Context(), ws.key))
	for i := range kinds {
		assert.Zero(t, running(t, "sleep", strconv.Itoa(secs+i)), "gone once the window is: %q", kinds[i])
	}
	assert.Nil(t, recorded())
	windows, _, err := l.terminalWindows(t.Context(), c, osUser, 7)
	require.NoError(t, err)
	assert.NotContains(t, windows, "t1", "the window is gone")

	next, err := u.EnsureTerminalWindow(t.Context(), ws.key)
	require.NoError(t, err)
	holding()
	execID := recorded().Exec
	shell, err := strconv.Atoi(tmuxOut("display-message", "-p", "-t", next, "#{pane_pid}"))
	require.NoError(t, err)
	u.StopTerminals()
	// on macOS launchd reaps it, a moment later
	assert.Eventually(t, func() bool { return errors.Is(syscall.Kill(shell, 0), syscall.ESRCH) }, 5*time.Second, 10*time.Millisecond,
		"the shell's launcher ends with the server")
	state, err := l.terminalExecState(execID)
	require.NoError(t, err)
	assert.Equal(t, "done", state, "having confirmed its processes gone")
}

// TestTerminalDrain ends a workspace's terminal window before the folder is removed, without the removal waiting for
// it: the first try finds the window closing and leaves the folder, a later one removes it once the window's launcher
// confirmed its processes gone. A window whose server went with the runner is forgotten when the host starts again.
func TestTerminalDrain(t *testing.T) {
	tmux := tmuxForTest(t)
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, func(c *AdminConfig) { c.Tmux = tmux })
	l := lease(cloneURL, base, true)
	ws, _ := prepare(t, u, l)
	u.StartTerminals(t.Context())
	defer u.StopTerminals()
	_, err := u.EnsureTerminalWindow(t.Context(), ws.key)
	require.NoError(t, err)
	reports, err := u.Workspaces()
	require.NoError(t, err)
	require.Len(t, reports, 1)
	secs := 7100000 + os.Getpid()%100000*10
	layout := c.layout(c.Users["2"])
	require.Eventually(t, func() bool {
		rec, _, _ := u.records.load(ws.key)
		state, err := layout.terminalExecState(rec.Terminal.Exec)
		return err == nil && state == "running"
	}, 10*time.Second, 20*time.Millisecond)
	windows, _, err := layout.terminalWindows(t.Context(), c, c.Users["2"], 7)
	require.NoError(t, err)
	// a shell deaf to hangups and terminations holds the window for the launcher's grace period, then is killed
	_, err = layout.tmux(t.Context(), c, c.Users["2"], "send-keys", "-t", windows["t1"][0], fmt.Sprintf("trap '' HUP TERM; sleep %d", secs), "Enter")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return running(t, "sleep", strconv.Itoa(secs)) == 1 }, 10*time.Second, 20*time.Millisecond)

	removal := agent.WorkspaceRemoval{WorkspaceReport: reports[0], Reason: agent.RemovalTaskDone}
	_, err = u.Cleanup(t.Context(), removal)
	require.NoError(t, err)
	_, err = os.Stat(ws.Dir())
	require.NoError(t, err, "the folder stays while its window closes")
	require.Eventually(t, func() bool {
		_, err := u.Cleanup(t.Context(), removal)
		require.NoError(t, err)
		_, has, err := u.records.load(ws.key)
		return err == nil && !has
	}, 10*time.Second, 50*time.Millisecond)
	assert.Zero(t, running(t, "sleep", strconv.Itoa(secs)), "the window's processes ended before the folder went")
	_, err = os.Stat(ws.Dir())
	assert.ErrorIs(t, err, os.ErrNotExist)

	ws, _ = prepare(t, u, l)
	_, err = u.EnsureTerminalWindow(t.Context(), ws.key)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		rec, _, _ := u.records.load(ws.key)
		state, err := layout.terminalExecState(rec.Terminal.Exec)
		return err == nil && state == "running"
	}, 10*time.Second, 20*time.Millisecond)
	u.StopTerminals()
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	rec, _, err := u.records.load(ws.key)
	require.NoError(t, err)
	assert.Nil(t, rec.Terminal, "a window that ended with the server is forgotten at the next start")
}

// TestTerminalPrepare keeps a workspace's terminal shell when a turn's prepare leaves the folder as it is, and ends its
// window before a prepare changes or sets aside the folder, deciding again once it ended. A person's first terminal in
// a repo makes their project folder at the default branch, which their later ones never change.
func TestTerminalPrepare(t *testing.T) {
	tmux := tmuxForTest(t)
	cloneURL, base, bare := gitServerAt(t)
	u, c := testSandbox(t, func(c *AdminConfig) { c.Tmux = tmux })
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	u.StartTerminals(t.Context())
	defer u.StopTerminals()
	layout, osUser := c.layout(c.Users["2"]), c.Users["2"]
	shell := func(k Key) string { // the window's launcher, or "" without a window
		windows, _, err := layout.terminalWindows(t.Context(), c, osUser, 7)
		require.NoError(t, err)
		name, err := terminalWindowName(k)
		require.NoError(t, err)
		return windows[name][2]
	}
	terminal := func(k Key) *TerminalWindow {
		rec, _, err := u.records.load(k)
		require.NoError(t, err)
		return rec.Terminal
	}

	_, err := u.EnsureTerminalWindow(t.Context(), ws.key)
	require.NoError(t, err)
	pid := shell(ws.key)
	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	assert.Equal(t, pid, shell(ws.key), "a turn that keeps the folder keeps the shell")

	moved := pushTo(t, bare, "task/1-x", "upstream.txt")
	ws, _ = prepare(t, u, lease(cloneURL, moved, true))
	assert.Equal(t, moved, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"), "the folder moves")
	assert.Empty(t, shell(ws.key), "once its window ended")
	assert.Nil(t, terminal(ws.key))

	_, err = u.EnsureTerminalWindow(t.Context(), ws.key)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		state, err := layout.terminalExecState(terminal(ws.key).Exec)
		return err == nil && state == "running"
	}, 10*time.Second, 20*time.Millisecond, "its shell runs before the folder breaks")
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".git"), []byte("gitdir: /nowhere\n"), 0o644))
	ws, _ = prepare(t, u, lease(cloneURL, moved, true))
	assert.Empty(t, shell(ws.key), "a folder is set aside only once its window ended")
	damaged, err := u.records.listDamaged()
	require.NoError(t, err)
	assert.Len(t, damaged, 1)

	// a first terminal's token never follows a redirect, wherever it leads
	var leaked atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); ok {
			leaked.Store(true)
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="elsewhere"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer elsewhere.Close()
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer redirecting.Close()
	_, redirectErr := u.EnsureTerminalProject(t.Context(), 2, TerminalProject{Repo: 8, CloneURL: redirecting.URL + "/repo.git", Branch: "master", BaseSHA: base, Token: testToken})
	require.Error(t, redirectErr)
	assert.False(t, leaked.Load(), "the token went nowhere else")

	p := TerminalProject{Repo: 7, CloneURL: cloneURL, Branch: "master", BaseSHA: base, Token: testToken}
	key, err := u.EnsureTerminalProject(t.Context(), 2, p)
	require.NoError(t, err)
	project := layout.workspace(7, agent.WorkspaceProjectFolder, 0)
	assert.Equal(t, base, sh(t, project, "git", "rev-parse", "HEAD"))
	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	assert.Zero(t, rec.LastTask, "made by a terminal, for no task")
	assert.Empty(t, rec.Tasks)
	require.NoError(t, os.WriteFile(filepath.Join(project, "mine.txt"), []byte("mine"), 0o644))
	p.BaseSHA = moved
	again, err := u.EnsureTerminalProject(t.Context(), 2, p)
	require.NoError(t, err)
	assert.Equal(t, key, again)
	assert.FileExists(t, filepath.Join(project, "mine.txt"), "never changed once made")
	_, err = u.EnsureTerminalWindow(t.Context(), key)
	require.NoError(t, err)
}

// TestTerminalAttach attaches to a workspace's terminal window on a terminal of the size asked for, carries input and
// output, follows a resize, and attaches again to the same shell once the first attachment closed.
func TestTerminalAttach(t *testing.T) {
	tmux := tmuxForTest(t)
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, func(c *AdminConfig) { c.Tmux = tmux })
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	u.StartTerminals(t.Context())
	defer u.StopTerminals()
	_, err := u.EnsureTerminalWindow(t.Context(), ws.key)
	require.NoError(t, err)
	layout := c.layout(c.Users["2"])
	require.Eventually(t, func() bool {
		rec, _, _ := u.records.load(ws.key)
		state, err := layout.terminalExecState(rec.Terminal.Exec)
		return err == nil && state == "running"
	}, 10*time.Second, 20*time.Millisecond)

	attach := func(rows, cols int) *TerminalAttachment {
		a, err := u.AttachTerminal(t.Context(), ws.key, rows, cols)
		require.NoError(t, err)
		f, err := a.Receive()
		require.NoError(t, err)
		require.Equal(t, agent.TerminalReady, f.Type, "ready before any output")
		return a
	}
	until := func(a *TerminalAttachment, want string, poke ...string) { // the terminal shows want, asked for until it does
		done := make(chan error, 1)
		go func() {
			var seen strings.Builder
			for {
				f, err := a.Receive()
				switch {
				case err != nil:
					done <- err
					return
				case f.Type == agent.TerminalClosed:
					done <- fmt.Errorf("closed before %q showed: %q", want, seen.String())
					return
				}
				seen.Write(f.Data)
				if strings.Contains(seen.String(), want) {
					done <- nil
					return
				}
			}
		}()
		timeout, tick := time.After(10*time.Second), time.NewTicker(200*time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case err := <-done:
				require.NoError(t, err)
				return
			case <-tick.C:
				for _, p := range poke {
					require.NoError(t, a.Send([]byte(p)))
				}
			case <-timeout:
				require.FailNow(t, "the terminal never showed "+want)
			}
		}
	}

	a := attach(30, 100)
	require.NoError(t, a.Send([]byte("stty size\n")))
	until(a, "29 100") // tmux keeps a row of the terminal for its status line
	require.NoError(t, a.Resize(40, 120))
	until(a, "39 120", "stty size\n") // tmux resizes the shell's terminal after it was told, so ask again
	n := os.Getpid() % 100000
	require.NoError(t, a.Send(fmt.Appendf(nil, "ANORAK_MARK=$((%d+1)); echo set-$ANORAK_MARK\n", n)))
	until(a, "set-"+strconv.Itoa(n+1)) // the shell has it before the attachment closes
	require.NoError(t, a.Close())
	rec, _, err := u.records.load(ws.key)
	require.NoError(t, err)
	state, err := layout.terminalExecState(rec.Terminal.Exec)
	require.NoError(t, err)
	assert.Equal(t, "running", state, "the shell outlives the attachment")

	b := attach(30, 100)
	require.NoError(t, b.Send([]byte("echo marked-$ANORAK_MARK\n")))
	until(b, "marked-"+strconv.Itoa(n+1))
	require.NoError(t, b.Close())
	d := attach(30, 100)
	require.NoError(t, d.cmd.Process.Kill())
	_ = d.Close()
	require.Eventually(t, func() bool {
		sessions, err := layout.tmux(t.Context(), c, c.Users["2"], "list-sessions", "-F", "#{session_name}")
		return err == nil && sessions == "r7"
	}, 10*time.Second, 20*time.Millisecond, "no attachment leaves its session, even one whose launcher was killed")

	// closing the window, as a drain does, ends its attachments first, saying why
	e := attach(30, 100)
	require.NoError(t, u.CloseTerminalWindow(t.Context(), ws.key))
	for {
		f, err := e.Receive()
		require.NoError(t, err)
		if f.Type == agent.TerminalClosed {
			break
		}
	}
	assert.True(t, e.Drained())
	require.NoError(t, e.Close())
	rec, _, err = u.records.load(ws.key)
	require.NoError(t, err)
	assert.Nil(t, rec.Terminal)

	// a drain that doesn't wait, as a save's or a removal's, also ends the attachments first, and the window only once
	// they have
	_, err = u.EnsureTerminalWindow(t.Context(), ws.key)
	require.NoError(t, err)
	f := attach(30, 100)
	drain := func() (open bool, err error) {
		unlock, err := u.lockScopeCtx(t.Context(), ws.key)
		if err != nil {
			return false, err
		}
		defer unlock()
		rec, _, err := u.records.load(ws.key)
		if err != nil {
			return false, err
		}
		open, killed, err := u.drainTerminal(t.Context(), rec)
		if err == nil && killed {
			err = errors.New("the window's launcher was killed")
		}
		return open, err
	}
	open, err := drain()
	require.NoError(t, err)
	assert.True(t, open, "the first drain only asks")
	rec, _, err = u.records.load(ws.key)
	require.NoError(t, err)
	assert.NotNil(t, rec.Terminal)
	var drainErr error
	require.Eventually(t, func() bool {
		open, drainErr = drain()
		return drainErr != nil || !open
	}, 10*time.Second, 50*time.Millisecond)
	require.NoError(t, drainErr)
	assert.True(t, f.Drained())
	require.NoError(t, f.Close())
}

// TestByteQueue holds what waits up to its bound, refusing whatever would pass it rather than dropping part, and
// hands everything over at once.
func TestByteQueue(t *testing.T) {
	q := newByteQueue()
	assert.True(t, q.push(make([]byte, terminalQueueBytes-1)))
	assert.True(t, q.push([]byte{1}))
	assert.False(t, q.push([]byte{2}), "one byte past the bound is refused")
	select {
	case <-q.ready:
	default:
		require.FailNow(t, "the queue says it holds something")
	}
	chunks := q.take()
	require.Len(t, chunks, 2)
	assert.Empty(t, q.take())
	assert.True(t, q.push(make([]byte, terminalQueueBytes)), "room again once taken")
}

// TestAccountModeTerminal opens a terminal as the account as it is: its home, and a login shell that reads its profile.
func TestAccountModeTerminal(t *testing.T) {
	tmux := tmuxForTest(t)
	cloneURL, base := gitServer(t)
	me, err := user.Current()
	require.NoError(t, err)
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, ".profile"), []byte("export ANORAK_PROFILE=read\n"), 0o644))
	t.Setenv(testHomeEnv, home)
	t.Setenv(testShellEnv, "/bin/sh") // whose login reads ~/.profile, whatever the account's own shell is
	defer test.MockVariableValue(&lookupUser)()
	defer test.MockVariableValue(&shellOf)()
	useTestHome()

	u, _ := testSandbox(t, func(c *AdminConfig) {
		c.Mode, c.Root, c.Users, c.Tmux = ModeAccount, "", map[string]string{"2": me.Username}, tmux
	})
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	u.StartTerminals(t.Context())
	defer u.StopTerminals()
	_, err = u.EnsureTerminalWindow(t.Context(), ws.key)
	require.NoError(t, err)
	var a *TerminalAttachment
	require.Eventually(t, func() bool {
		a, err = u.AttachTerminal(t.Context(), ws.key, 30, 100)
		return err == nil
	}, 10*time.Second, 50*time.Millisecond)
	f, err := a.Receive()
	require.NoError(t, err)
	require.Equal(t, agent.TerminalReady, f.Type)

	want := "home=" + home + " profile=read tmux=yes"
	seen := make(chan string, 1)
	go func() {
		var out strings.Builder
		for !strings.Contains(out.String(), want) {
			f, err := a.Receive()
			if err != nil || f.Type == agent.TerminalClosed {
				break
			}
			out.Write(f.Data)
		}
		seen <- out.String()
	}()
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case out := <-seen:
			require.Contains(t, out, want)
			return
		case <-tick.C:
			require.NoError(t, a.Send([]byte("echo home=$HOME profile=$ANORAK_PROFILE tmux=${TMUX:+yes}\r")))
		case <-timeout:
			require.FailNow(t, "the terminal never showed "+want)
		}
	}
}

// TestEngineLogin runs an engine's own sign-in on a terminal as the person, from the sandbox's table alone, with the
// engine's environment and no git credential, carries what it shows and what is typed, and ends with its status.
func TestEngineLogin(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(fake, []byte("#!/bin/sh\necho \"args: $*\"\necho \"term=$TERM token=${ANORAK_GIT_TOKEN-none}\"\nread code\necho \"code: $code\"\nexit 3\n"), 0o755))
	u, _ := testSandbox(t, func(c *AdminConfig) { c.Engines = map[string]string{"claude": fake} })
	assert.True(t, u.EngineLoginsAvailable())
	_, err := u.OpenEngineLogin(t.Context(), runner.EngineLoginOpen{Person: 2, Engine: "claude", Action: "setup-token", Rows: 24, Cols: 80})
	require.Error(t, err, "only the table's actions")
	_, err = u.OpenEngineLogin(t.Context(), runner.EngineLoginOpen{Person: 5, Engine: "claude", Action: agent.EngineLogin, Rows: 24, Cols: 80})
	require.ErrorIs(t, err, runner.ErrTerminalUnmapped)
	_, err = u.OpenEngineLogin(t.Context(), runner.EngineLoginOpen{Person: 2, Engine: "codex", Action: agent.EngineLogin, Rows: 24, Cols: 80})
	require.Error(t, err, "only an engine the config names a program for")

	a, err := u.OpenEngineLogin(t.Context(), runner.EngineLoginOpen{Person: 2, Engine: "claude", Action: agent.EngineLogin, Rows: 24, Cols: 80})
	require.NoError(t, err)
	defer a.Close()
	f, err := a.Receive()
	require.NoError(t, err)
	require.Equal(t, agent.TerminalReady, f.Type)
	var seen strings.Builder
	read := func(want string) {
		for !strings.Contains(seen.String(), want) {
			f, err := a.Receive()
			require.NoError(t, err)
			require.NotEqual(t, agent.TerminalClosed, f.Type, "closed before %q showed: %q", want, seen.String())
			seen.Write(f.Data)
		}
	}
	read("term=xterm-256color token=none")
	assert.Contains(t, seen.String(), "args: auth login", "the engine's own sign-in")
	require.NoError(t, a.Send([]byte("abc\r")))
	read("code: abc")
	for {
		f, err := a.Receive()
		require.NoError(t, err)
		if f.Type == agent.TerminalClosed {
			assert.Equal(t, agent.TerminalEnded, f.Reason)
			assert.EqualValues(t, 3, f.Status, "the program's own status")
			break
		}
	}
}

// TestEngineLoginLimit ends a sign-in that outlasts its limit, with every process it started, also one that left its
// session and ignores being asked to end.
func TestEngineLoginLimit(t *testing.T) {
	t.Setenv(testEngineLoginLimitEnv, "1s")
	fake := filepath.Join(t.TempDir(), "codex")
	require.NoError(t, os.WriteFile(fake, []byte(stubbornLogin), 0o755))
	u, c := testSandbox(t, func(c *AdminConfig) { c.Engines = map[string]string{"codex": fake} })
	a, err := u.OpenEngineLogin(t.Context(), runner.EngineLoginOpen{Person: 2, Engine: "codex", Action: agent.EngineLogin, Rows: 24, Cols: 80})
	require.NoError(t, err)
	defer a.Close()
	for {
		f, err := a.Receive()
		require.NoError(t, err)
		if f.Type == agent.TerminalClosed {
			break
		}
	}
	b, err := os.ReadFile(filepath.Join(c.layout(c.Users["2"]).home(), "stubborn"))
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }, 5*time.Second, 20*time.Millisecond,
		"the process that left its session is gone too")
}

// stubbornLogin is an engine's sign-in that starts a process which leaves its session and ignores being asked to end,
// writing its process ID to stubborn in the home, and then waits.
const stubbornLogin = `#!/bin/sh
` + setsidCommand + ` sh -c 'trap "" TERM; echo $$ > stubborn; exec sleep 300' &
while [ ! -s stubborn ]; do sleep 0.01; done
echo waiting
read x
`

// TestEngineLoginRunnerGone ends a sign-in with everything it started when the runner goes, also when the frames the
// launcher still has for it have nowhere to go.
func TestEngineLoginRunnerGone(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "codex")
	require.NoError(t, os.WriteFile(fake, []byte(stubbornLogin), 0o755))
	u, c := testSandbox(t, func(c *AdminConfig) { c.Engines = map[string]string{"codex": fake} })
	standIn := exec.Command("sleep", "300") // the runner
	require.NoError(t, standIn.Start())
	defer func() {
		_ = standIn.Process.Kill()
		_ = standIn.Wait()
	}()
	out, w, err := os.Pipe()
	require.NoError(t, err)
	cmd := u.command(t.Context(), c.Users["2"], 2, "engine-login", "--runner-pid", strconv.Itoa(standIn.Process.Pid),
		"--rows", "24", "--cols", "80", "--", "codex", agent.EngineLogin)
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	cmd.Stdout = w
	require.NoError(t, cmd.Start())
	w.Close()
	defer stdin.Close()
	home := c.layout(c.Users["2"]).home()
	require.Eventually(t, func() bool {
		b, _ := os.ReadFile(filepath.Join(home, "stubborn"))
		return len(b) > 0
	}, 10*time.Second, 10*time.Millisecond)
	b, err := os.ReadFile(filepath.Join(home, "stubborn"))
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	require.NoError(t, err)

	out.Close() // the runner's end of the frames goes with it
	require.NoError(t, standIn.Process.Kill())
	_ = standIn.Wait()
	_ = cmd.Wait()
	require.Eventually(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }, 5*time.Second, 20*time.Millisecond,
		"the process that left its session is gone too")
}
