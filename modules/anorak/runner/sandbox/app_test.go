// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testAppName is the name the test binary runs under as a task's app, and testAppGraceEnv sets the launcher's grace
// for a stopped app.
const testAppName, testAppGraceEnv = "test-app", "ANORAK_SANDBOX_TEST_APP_GRACE"

// serveTestApp is the test's app: it prints its process ID, then listen listens on a loopback port and says which,
// echo also answers each connection with what it reads, spawn also starts a detached copy of itself that listens on
// another, deaf ignores SIGTERM while it listens, print writes n lines of output, and exit ends with that status.
func serveTestApp(args []string) {
	fmt.Printf("pid %d\n", os.Getpid())
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(3)
		}
		_, port, _ := net.SplitHostPort(l.Addr().String())
		fmt.Printf("port %s\n", port)
		return l
	}
	switch args[0] {
	case "echo":
		go echoEach(listen())
	case "spawn":
		cmd := exec.Command(os.Args[0], "listen") //nolint:gosec // the test binary, as the test app
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Stdout = os.Stdout
		if cmd.Start() != nil {
			os.Exit(3)
		}
		listen()
	case "listen":
		listen()
	case "deaf":
		signal.Ignore(syscall.SIGTERM)
		listen()
	case "print":
		n, _ := strconv.Atoi(args[1])
		for i := range n {
			fmt.Printf("line %d\n", i)
		}
	case "exit":
		n, _ := strconv.Atoi(args[1])
		os.Exit(n)
	}
	time.Sleep(time.Hour) // select {} counts as a deadlock in a binary built without cgo
}

// appTest is a sandbox that runs apps, with the test app on its path, and a task's build folder ready.
type appTest struct {
	u    *UnixUser
	c    *AdminConfig
	ws   *workspace
	l    layout
	bin  string
	url  string
	bare string
	base string
}

func newAppTest(t *testing.T, mutate func(*AdminConfig)) *appTest {
	bin := t.TempDir()
	exe, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, os.Symlink(exe, filepath.Join(bin, testAppName)))
	cloneURL, base, bare := gitServerAt(t)
	u, c := testSandbox(t, func(c *AdminConfig) {
		c.Previews, c.Path = true, bin+":/usr/bin:/bin"
		if mutate != nil {
			mutate(c)
		}
	})
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	u.StartApps(t.Context())
	t.Cleanup(u.StopApps)
	return &appTest{u: u, c: c, ws: ws, l: c.layout(c.Users["2"]), bin: bin, url: cloneURL, bare: bare, base: base}
}

func (a *appTest) start(t *testing.T, task int64, args ...string) string {
	t.Helper()
	run := uuid.Must(uuid.NewV7()).String()
	require.NoError(t, a.u.StartApp(t.Context(), AppStart{Person: 2, Repo: 7, Kind: agent.WorkspaceBuild, Task: task, Run: run, Command: append([]string{testAppName}, args...), Dir: "."}))
	return run
}

// report is the run's report, or nil once it isn't reported.
func (a *appTest) report(t *testing.T, run string) *agent.AppReport {
	t.Helper()
	reports, err := a.u.AppReports(t.Context())
	require.NoError(t, err)
	for _, r := range reports {
		if r.Run == run {
			require.NoError(t, r.Valid())
			return &r
		}
	}
	return nil
}

func (a *appTest) waitRunning(t *testing.T, run string, ports int) *agent.AppReport {
	t.Helper()
	var r *agent.AppReport
	require.Eventually(t, func() bool {
		r = a.report(t, run)
		return r != nil && r.State == agent.AppRunning && len(r.Ports) == ports
	}, 10*time.Second, 20*time.Millisecond, "the app listens")
	return r
}

func (a *appTest) record(t *testing.T) *Record {
	t.Helper()
	rec, _, err := a.u.records.load(a.ws.key)
	require.NoError(t, err)
	return rec
}

// output is what the app printed, from its output file.
func (a *appTest) output(t *testing.T) string {
	t.Helper()
	b, err := readAppOutput(a.l.appOutputPath(a.record(t).App.Exec), appOutputKeep)
	require.NoError(t, err)
	return string(b)
}

// pids are the process IDs the app's processes printed.
func (a *appTest) pids(t *testing.T) []int {
	var pids []int
	for line := range strings.SplitSeq(a.output(t), "\n") {
		if p, ok := strings.CutPrefix(line, "pid "); ok {
			n, err := strconv.Atoi(p)
			require.NoError(t, err)
			pids = append(pids, n)
		}
	}
	return pids
}

func (l layout) appOutputPath(exec string) string {
	return filepath.Join(l.appOutputDir(), exec+".log")
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// listening reports whether something answers on the loopback port.
func listening(port int) bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
	if err == nil {
		c.Close()
	}
	return err == nil
}

// TestAppOutlivesTurn keeps a task's app running across its turns and a prepare that leaves the folder as it is,
// reporting its port; the host's own app is stopped by StopApps and settled as host_stopped after a restart.
func TestAppOutlivesTurn(t *testing.T) {
	a := newAppTest(t, nil)
	run := a.start(t, 1, "listen")
	r := a.waitRunning(t, run, 1)
	assert.Equal(t, agent.AppSourceAgent, r.Source)
	assert.EqualValues(t, 1, r.Task)
	assert.True(t, listening(r.Ports[0]))
	pids := a.pids(t)
	require.Len(t, pids, 1)

	var stderr bytes.Buffer
	p, err := a.ws.Start(t.Context(), &stderr, "sh", "-c", "true")
	require.NoError(t, err)
	require.NoError(t, p.Wait())
	ws, _ := prepare(t, a.u, lease(a.url, a.base, true))
	assert.Equal(t, a.ws.Dir(), ws.Dir())
	assert.True(t, alive(pids[0]), "a turn and a prepare that keeps the folder keep the app")
	assert.Equal(t, r.Ports, a.report(t, run).Ports)
	assert.ErrorIs(t, a.u.StartApp(t.Context(), AppStart{Person: 2, Repo: 7, Kind: agent.WorkspaceBuild, Task: 1, Run: uuid.Must(uuid.NewV7()).String(), Command: []string{testAppName, "listen"}, Dir: "."}), ErrAppRunning, "one app per folder")

	a.u.StopApps()
	assert.False(t, alive(pids[0]), "the app ends with the host's program")
	r = a.report(t, run)
	require.NotNil(t, r, "an ended run is reported until the server confirms it")
	assert.Equal(t, agent.AppStopped, r.State)
	assert.Equal(t, agent.AppStopHostStopped, r.Reason)

	rec := a.record(t)
	rec.App.State, rec.App.Reason, rec.App.Ended = agent.AppRunning, "", 0 // as a runner killed outright leaves it
	require.NoError(t, a.u.records.save(rec))
	_, err = a.u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.Equal(t, agent.AppStopped, a.record(t).App.State, "a restart never takes an app over")
	assert.Equal(t, agent.AppStopHostStopped, a.record(t).App.Reason)
	stops := []agent.AppStop{{Run: run, Reason: agent.AppStopDriver}}
	require.NoError(t, a.u.StopAppRuns(t.Context(), stops, nil))
	assert.NotNil(t, a.report(t, run), "a stop answering a heartbeat that didn't report the end confirms nothing")
	require.NoError(t, a.u.StopAppRuns(t.Context(), stops, []string{run}))
	assert.Nil(t, a.report(t, run), "the server confirmed it")
	assert.FileExists(t, a.l.appOutputPath(rec.App.Exec), "its output stays with the record")
}

// TestAppStop ends the app's whole tree, a detached child too, on the server's word, and kills a process deaf to
// SIGTERM once its grace is over; an app that ends by itself is exited or crashed.
func TestAppStop(t *testing.T) {
	t.Setenv(testAppGraceEnv, "500ms")
	a := newAppTest(t, nil)
	run := a.start(t, 1, "spawn")
	r := a.waitRunning(t, run, 2)
	pids := a.pids(t)
	require.Len(t, pids, 2)
	require.NoError(t, a.u.StopAppRuns(t.Context(), []agent.AppStop{{Run: run, Reason: agent.AppStopDriver}}, nil))
	require.Eventually(t, func() bool { r = a.report(t, run); return r.State == agent.AppStopped }, 10*time.Second, 20*time.Millisecond)
	assert.Positive(t, r.Ended)
	firstRun, first := run, a.record(t).App.Exec
	assert.Equal(t, agent.AppStopDriver, r.Reason)
	for _, pid := range pids {
		assert.False(t, alive(pid), "every process of the app ended")
	}

	run = a.start(t, 1, "deaf")
	a.waitRunning(t, run, 1)
	deaf := a.pids(t)
	require.NoError(t, a.u.stopApp(t.Context(), a.ws.key, firstRun, agent.AppStopAgent))
	assert.True(t, alive(deaf[0]), "a stop of an earlier run leaves the one now running")
	started := time.Now()
	require.NoError(t, a.u.StopApp(t.Context(), a.ws.key, agent.AppStopAgent))
	assert.GreaterOrEqual(t, time.Since(started), 500*time.Millisecond, "SIGTERM first")
	assert.False(t, alive(deaf[0]), "then SIGKILL")

	deafRun := run
	run = a.start(t, 1, "exit", "3") // at once: the stopped launcher's own end never overwrites it
	require.Eventually(t, func() bool { r = a.report(t, run); return r.State == agent.AppCrashed }, 10*time.Second, 20*time.Millisecond)
	assert.Equal(t, "3", r.Status)
	assert.Equal(t, deafRun, a.record(t).AppsBefore[0].Run, "the run it replaced is kept")
	assert.FileExists(t, a.l.appOutputPath(first), "and one the server hasn't confirmed")
	printed, err := a.u.AppOutput(t.Context(), firstRun)
	require.NoError(t, err)
	assert.Contains(t, string(printed), "pid ", "whose driver still reads what it printed")
	_, err = a.u.AppOutput(t.Context(), uuid.Must(uuid.NewV7()).String())
	require.ErrorIs(t, err, runner.ErrAppNotFound)
	crashed := run
	run = a.start(t, 1, "exit", "0")
	require.Eventually(t, func() bool { r = a.report(t, run); return r.State == agent.AppExited }, 10*time.Second, 20*time.Millisecond)
	assert.Equal(t, agent.AppCrashed, a.report(t, crashed).State, "reported until the server confirms it")
	require.Eventually(t, func() bool { // a stop finding the record held is asked again, as at the next heartbeat
		require.NoError(t, a.u.StopAppRuns(t.Context(), []agent.AppStop{{Run: firstRun, Reason: agent.AppStopDriver}}, []string{firstRun}))
		return a.report(t, firstRun) == nil
	}, 10*time.Second, 20*time.Millisecond)
	run = a.start(t, 1, "exit", "0")
	require.Eventually(t, func() bool { r = a.report(t, run); return r.State == agent.AppExited }, 10*time.Second, 20*time.Millisecond)
	assert.NoFileExists(t, a.l.appOutputPath(first), "a confirmed run goes once another replaced the one after it")
	assert.Len(t, a.record(t).AppsBefore, 3)
}

// TestAppDrain stops the app before a prepare moves the folder and before a removal, which waits for it; a launcher
// killed before it confirmed the app gone holds the folder for the host's admin.
func TestAppDrain(t *testing.T) {
	defer func(every time.Duration) { appSettleEvery = every }(appSettleEvery)
	appSettleEvery = 50 * time.Millisecond
	a := newAppTest(t, nil)
	run := a.start(t, 1, "listen")
	a.waitRunning(t, run, 1)
	pids := a.pids(t)
	moved := pushTo(t, a.bare, "task/1-x", "upstream.txt")
	ws, _ := prepare(t, a.u, lease(a.url, moved, true))
	assert.Equal(t, moved, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"), "the folder moves")
	assert.False(t, alive(pids[0]), "once its app ended")
	r := a.report(t, run)
	assert.Equal(t, agent.AppStopped, r.State)
	assert.Equal(t, agent.AppStopFolderMoved, r.Reason)

	run = a.start(t, 1, "listen")
	a.waitRunning(t, run, 1)
	pids = a.pids(t)
	reports, err := a.u.Workspaces()
	require.NoError(t, err)
	require.Len(t, reports, 1)
	removal := agent.WorkspaceRemoval{WorkspaceReport: reports[0], Reason: agent.RemovalTaskDone}
	_, err = a.u.Cleanup(t.Context(), removal)
	require.NoError(t, err)
	if rec, has, err := a.u.records.load(a.ws.key); err == nil && has { // the removal waits for the app it stopped
		require.Eventually(t, func() bool { return !appActive(a.record(t).App) }, 10*time.Second, 20*time.Millisecond)
		assert.Equal(t, agent.AppStopFolderRemoved, a.record(t).App.Reason, rec.App.Run)
	}
	require.Eventually(t, func() bool {
		_, err := a.u.Cleanup(t.Context(), removal)
		require.NoError(t, err)
		_, has, err := a.u.records.load(a.ws.key)
		return err == nil && !has
	}, 10*time.Second, 50*time.Millisecond)
	assert.False(t, alive(pids[0]), "the app ended before the folder went")
	assert.Nil(t, a.report(t, run), "the run goes with its record")

	// an earlier runner's launcher, still ending, holds the folder against a prepare that moves it
	ws, _ = prepare(t, a.u, lease(a.url, moved, true))
	a.ws = ws
	execID := strings.Repeat("ab", 16)
	release, err := a.l.holdExecution(execID)
	require.NoError(t, err)
	rec := a.record(t)
	rec.App = &AppRun{Run: uuid.Must(uuid.NewV7()).String(), Exec: execID, Task: 1, Dir: ".", Command: []string{testAppName}, Started: time.Now().Unix(), State: agent.AppRunning}
	require.NoError(t, a.u.records.save(rec))
	again := pushTo(t, a.bare, "task/1-x", "again.txt")
	_, _, err = a.u.Prepare(t.Context(), lease(a.url, again, true), false)
	assert.ErrorIs(t, err, runner.ErrWorkspaceHeld)
	a.u.cfg.PreviewMaxApps = 1
	_, err = a.u.admitApp()
	assert.ErrorIs(t, err, ErrAppLimit, "it holds a place on the host")
	a.u.cfg.PreviewMaxApps = 0
	release()
	require.Eventually(t, func() bool { return a.record(t).App.State == agent.AppStopped }, 10*time.Second, 20*time.Millisecond, "asked again until it ended")
	assert.Equal(t, agent.AppStopHostStopped, a.record(t).App.Reason)
	ws, _ = prepare(t, a.u, lease(a.url, again, true))
	assert.Equal(t, again, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))

	run = a.start(t, 1, "listen")
	a.waitRunning(t, run, 1)
	orphans := a.pids(t)
	t.Cleanup(func() { // its launcher, killed, can't end them
		for _, pid := range orphans {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	launchers := processesWith(t, "app-run")
	require.Len(t, launchers, 1)
	require.NoError(t, syscall.Kill(launchers[0], syscall.SIGKILL))
	require.Eventually(t, func() bool { return a.record(t).State == StateRecoveryRequired }, 10*time.Second, 20*time.Millisecond)
	r = a.report(t, run)
	assert.Equal(t, agent.AppCrashed, r.State)
	assert.Equal(t, "lost", r.Status)
}

// processesWith are the processes of this test whose command line holds arg.
func processesWith(t *testing.T, arg string) []int {
	t.Helper()
	out, err := exec.Command("ps", "-eo", "pid=,args=").Output()
	require.NoError(t, err)
	var pids []int
	for line := range strings.SplitSeq(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) > 1 && slices.Contains(f[1:], arg) && strings.Contains(line, "-test.run=^$") {
			pid, err := strconv.Atoi(f[0])
			require.NoError(t, err)
			pids = append(pids, pid)
		}
	}
	return pids
}

// TestAppPorts reports only the ports the app's own processes listen on: not one this test holds, nor one the server
// reserved.
func TestAppPorts(t *testing.T) {
	mine, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer mine.Close()
	a := newAppTest(t, nil)
	run := a.start(t, 1, "listen")
	r := a.waitRunning(t, run, 1)
	assert.NotEqual(t, mine.Addr().String(), "127.0.0.1:"+strconv.Itoa(r.Ports[0]))
	assert.Contains(t, a.output(t), fmt.Sprintf("port %d\n", r.Ports[0]))
	a.u.SetReservedPorts(r.Ports)
	assert.Empty(t, a.report(t, run).Ports, "the server's own ports are never an app's")
}

// TestAppLimits refuses an app outside a task's folder or past the admin's limit, and a host whose admin didn't allow
// apps. The output file keeps the app's latest lines, readable only by the person.
func TestAppLimits(t *testing.T) {
	a := newAppTest(t, func(c *AdminConfig) { c.PreviewMaxApps = 1 })
	start := func(kind agent.WorkspaceKind, task int64, dir string) error {
		return a.u.StartApp(t.Context(), AppStart{Person: 2, Repo: 7, Kind: kind, Task: task, Run: uuid.Must(uuid.NewV7()).String(), Command: []string{testAppName, "print", "3"}, Dir: dir})
	}
	assert.Error(t, start(agent.WorkspacePlan, 1, "."), "not in a planning copy")
	assert.Error(t, start(agent.WorkspaceBuild, 1, "../x"))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(a.ws.Dir(), "out")))
	assert.Nil(t, a.record(t).App, "a start refused before it began leaves nothing")
	assert.Error(t, start(agent.WorkspaceBuild, 1, "out"), "a symlink leads nowhere outside")
	assert.Equal(t, agent.AppCrashed, a.record(t).App.State, "the launcher refused it")
	assert.Equal(t, "not started", a.record(t).App.Status)
	require.NoError(t, start(agent.WorkspaceBuild, 1, "."))
	require.Eventually(t, func() bool { return strings.Contains(a.output(t), "line 2\n") }, 10*time.Second, 20*time.Millisecond)
	fi, err := os.Stat(a.l.appOutputPath(a.record(t).App.Exec))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	l2 := lease(a.url, a.base, true)
	l2.Task, l2.Branch = 2, "master"
	prepare(t, a.u, l2)
	assert.ErrorIs(t, start(agent.WorkspaceBuild, 2, "."), ErrAppLimit)
	require.NoError(t, a.u.StopApp(t.Context(), a.ws.key, agent.AppStopDriver))
	errs := make(chan error, 2)
	for task := range int64(2) {
		go func() { errs <- start(agent.WorkspaceBuild, task+1, ".") }()
	}
	refused := 0
	for range 2 {
		if err := <-errs; err != nil {
			assert.ErrorIs(t, err, ErrAppLimit)
			refused++
		}
	}
	assert.Equal(t, 1, refused, "two starts at once take the last place once")

	off := newAppTest(t, nil)
	off.u.cfg.Previews = false
	assert.ErrorIs(t, off.u.StartApp(t.Context(), AppStart{Person: 2, Repo: 7, Kind: agent.WorkspaceBuild, Task: 1, Run: uuid.Must(uuid.NewV7()).String(), Command: []string{testAppName}, Dir: "."}), errNoPreviews)
	assert.False(t, off.u.PreviewsAvailable())
}

// TestAppOutput keeps the last 256 KiB of what an app wrote, and a reader always finds a whole file.
func TestAppOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.log")
	o, err := createAppOutput(dir, "out.log")
	require.NoError(t, err)
	defer o.Close()
	var all bytes.Buffer
	for i := 0; all.Len() < 1024*1024; i++ {
		chunk := bytes.Repeat([]byte{byte('a' + i%26)}, 1+i*37%9000)
		n, err := o.Write(chunk)
		require.NoError(t, err)
		require.Equal(t, len(chunk), n)
		all.Write(chunk)
		got, err := readAppOutput(path, appOutputKeep)
		require.NoError(t, err)
		require.Equal(t, all.Bytes()[all.Len()-len(got):], got)
		require.Len(t, got, min(all.Len(), appOutputKeep))
	}
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.LessOrEqual(t, fi.Size(), int64(appOutputKeep+appOutputSlack))
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	assert.NoFileExists(t, path+appOutputNext)
	got, err := readAppOutput(path, appOutputKeep)
	require.NoError(t, err)
	assert.Equal(t, all.Bytes()[all.Len()-appOutputKeep:], got)
}

// TestAppTerminalPorts reports the ports the processes of a task's terminal window listen on, as the Terminal's.
func TestAppTerminalPorts(t *testing.T) {
	tmux := tmuxForTest(t)
	a := newAppTest(t, func(c *AdminConfig) { c.Tmux = tmux })
	a.u.StartTerminals(t.Context())
	defer a.u.StopTerminals()
	_, err := a.u.EnsureTerminalWindow(t.Context(), a.ws.key)
	require.NoError(t, err)
	windows, _, err := a.l.terminalWindows(t.Context(), a.c, a.c.Users["2"], 7)
	require.NoError(t, err)
	_, err = a.l.tmux(t.Context(), a.c, a.c.Users["2"], "send-keys", "-t", windows["t1"][0], testAppName+" listen", "Enter")
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		reports, err := a.u.AppReports(t.Context())
		require.NoError(t, err)
		return len(reports) == 1 && reports[0].Source == agent.AppSourceTerminal && len(reports[0].Ports) == 1 && reports[0].Valid() == nil &&
			reports[0].Window == a.record(t).Terminal.Exec
	}, 15*time.Second, 100*time.Millisecond)
}

// echoEach answers every connection l accepts with what it reads.
func echoEach(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			_, _ = io.Copy(c, c)
		}()
	}
}

// TestAppDial connects to an app's port only once its launcher proved the app accepted that very connection: not to a
// port the app doesn't listen on, one of the server's, another person's, task's or run's app, or a stopped app, and
// the launcher proves no connection a process outside the app holds.
func TestAppDial(t *testing.T) {
	mine, err := net.Listen("tcp", "127.0.0.1:0") // the test's own, outside the app's processes
	require.NoError(t, err)
	defer mine.Close()
	go echoEach(mine)
	a := newAppTest(t, nil)
	run := a.start(t, 1, "echo")
	port := a.waitRunning(t, run, 1).Ports[0]
	d := runner.AppDial{Person: 2, Repo: 7, Kind: agent.WorkspaceBuild, Task: 1, Run: run, Port: port}

	c, err := a.u.DialApp(t.Context(), d)
	require.NoError(t, err)
	_, err = c.Write([]byte("hi"))
	require.NoError(t, err)
	got := make([]byte, 2)
	require.NoError(t, c.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err = io.ReadFull(c, got)
	require.NoError(t, err)
	assert.Equal(t, "hi", string(got))
	require.NoError(t, c.Close())

	minePort := int(tcpAddrPort(mine.Addr()).Port())
	for _, change := range []func(*runner.AppDial){
		func(d *runner.AppDial) { d.Port = minePort },
		func(d *runner.AppDial) { d.Person = 3 },
		func(d *runner.AppDial) { d.Task = 2 },
		func(d *runner.AppDial) { d.Repo = 8 },
		func(d *runner.AppDial) { d.Run = uuid.Must(uuid.NewV7()).String() },
	} {
		other := d
		change(&other)
		_, err := a.u.DialApp(t.Context(), other)
		require.ErrorIs(t, err, runner.ErrAppNotFound)
	}

	// a connection to the test's own listener, which the app's processes don't hold, proves nothing
	var pr *proofs
	a.u.apps.mu.Lock()
	for _, p := range a.u.apps.running {
		pr = p.proofs
	}
	a.u.apps.mu.Unlock()
	require.NotNil(t, pr)
	outside, err := net.Dial("tcp", mine.Addr().String())
	require.NoError(t, err)
	defer outside.Close()
	start := time.Now()
	assert.False(t, pr.prove(t.Context(), proofRequest{App: outside.RemoteAddr().String(), Peer: outside.LocalAddr().String()}))
	assert.GreaterOrEqual(t, time.Since(start), proofWithin-time.Millisecond, "it looked for a second before it said no")

	a.u.SetReservedPorts([]int{port})
	_, err = a.u.DialApp(t.Context(), d)
	require.ErrorIs(t, err, runner.ErrNotTheApp, "the server's own ports are never an app's")
	a.u.SetReservedPorts(nil)

	require.NoError(t, a.u.StopApp(t.Context(), a.ws.key, agent.AppStopDriver))
	_, err = a.u.DialApp(t.Context(), d)
	require.ErrorIs(t, err, runner.ErrAppNotFound)
}

// TestServeProofs looks for maxProofs proofs at once, each until its request's time: one that waited past its time for
// a slot is never looked for.
func TestServeProofs(t *testing.T) {
	var lines bytes.Buffer
	now := time.Now()
	for id := range int64(maxProofs + 1) {
		until := now.Add(300 * time.Millisecond)
		if id == maxProofs {
			until = now.Add(100 * time.Millisecond)
		}
		b, err := json.Marshal(proofRequest{ID: id + 1, App: "127.0.0.1:1", Peer: "127.0.0.1:2", Until: until.UnixMilli()})
		require.NoError(t, err)
		lines.Write(append(b, '\n'))
	}
	var mu sync.Mutex
	looked := map[int64]bool{}
	answers := make(chan proofAnswer, maxProofs+1)
	serveProofs(bufio.NewReader(&lines), func(req *proofRequest) []int {
		mu.Lock()
		looked[req.ID] = true
		mu.Unlock()
		return nil
	}, func(a proofAnswer) { answers <- a })
	for range maxProofs {
		assert.False(t, (<-answers).OK)
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Len(t, looked, maxProofs)
	assert.False(t, looked[maxProofs+1], "past its time before a slot freed")
}

// TestProveConnLate proves nothing when the holder is found only after the request's time.
func TestProveConnLate(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	c, err := net.Dial("tcp4", l.Addr().String())
	require.NoError(t, err)
	defer c.Close()
	accepted, err := l.Accept()
	require.NoError(t, err)
	defer accepted.Close()
	req := &proofRequest{App: c.RemoteAddr().String(), Peer: c.LocalAddr().String()}
	self := func(*proofRequest) []int { return []int{os.Getpid()} }
	assert.True(t, proveConn(req, time.Now().Add(time.Second), self))
	until := time.Now().Add(50 * time.Millisecond)
	assert.False(t, proveConn(req, until, func(r *proofRequest) []int {
		time.Sleep(time.Until(until) + 10*time.Millisecond) // the scan runs past it
		return self(r)
	}))
}
