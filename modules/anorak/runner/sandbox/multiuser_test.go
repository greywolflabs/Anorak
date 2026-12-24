// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTwoOSUsers runs the sandbox for two people as two real OS users, through sudo and a root-owned config, as a
// host admin sets it up, and takes a task over from one to the other. It needs passwordless sudo and the users named
// in ANORAK_SANDBOX_TEST_USERS, which CI has.
func TestTwoOSUsers(t *testing.T) {
	users := strings.Split(os.Getenv("ANORAK_SANDBOX_TEST_USERS"), ",")
	if len(users) != 2 {
		t.Skip("needs ANORAK_SANDBOX_TEST_USERS=<user>,<user> and passwordless sudo")
	}
	sudo := func(args ...string) {
		out, err := exec.Command("sudo", append([]string{"-n"}, args...)...).CombinedOutput()
		require.NoError(t, err, "sudo %v: %s", args, out)
	}
	// the launcher is this test binary, somewhere the sandbox users can run it
	binDir, err := os.MkdirTemp("", "anorak-sandbox-bin-") //nolint:usetesting // t.TempDir's parent is closed to the sandbox users, who run the launcher from it
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(binDir) })
	require.NoError(t, os.Chmod(binDir, 0o755))
	launcherBin := filepath.Join(binDir, "launcher")
	src, err := os.ReadFile(os.Args[0])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(launcherBin, src, 0o755))
	require.NoError(t, os.Symlink(launcherBin, filepath.Join(binDir, testAppName)))

	root := filepath.Join("/var/tmp", "anorak-sandboxes-"+strconv.Itoa(os.Getpid()))
	etc := filepath.Join("/etc", "anorak-sandbox-test-"+strconv.Itoa(os.Getpid()))
	t.Cleanup(func() { sudo("rm", "-rf", root, etc) })
	sudo("install", "-d", "-m", "0755", root, etc)
	for _, u := range users {
		sudo("install", "-d", "-o", u, "-m", "0700", filepath.Join(root, u))
	}
	tmux := findTmux(t)
	b, err := json.Marshal(AdminConfig{Users: map[string]string{"2": users[0], "4": users[1]}, Root: root, Engines: map[string]string{"sh": "/bin/sh"}, Tmux: tmux, Previews: true, Path: binDir + ":/usr/bin:/bin"})
	require.NoError(t, err)
	draft := filepath.Join(t.TempDir(), "sandbox.json")
	require.NoError(t, os.WriteFile(draft, b, 0o644))
	configPath := filepath.Join(etc, "sandbox.json")
	sudo("install", "-m", "0644", draft, configPath)

	u, err := NewUnixUser(configPath)
	require.NoError(t, err)
	u.KeepRecordsIn(t.TempDir())
	u.launcher = func(ctx context.Context, osUser string, args ...string) *exec.Cmd {
		// the launcher checks the config is root's for real here
		return exec.CommandContext(ctx, "sudo", append([]string{"-n", "-u", osUser, "env", helperEnv + "=1", "ANORAK_SANDBOX_STRICT=1", launcherBin, "-test.run=^$", "--"}, args...)...)
	}
	cloneURL, base := gitServer(t)
	prepare := func(person, task int64) *workspace {
		l := lease(cloneURL, base, false)
		l.CredentialOwner, l.Task = person, task
		ws, _, err := u.Prepare(t.Context(), l, false)
		require.NoError(t, err)
		w, ok := ws.(*workspace)
		require.True(t, ok)
		return w
	}
	shell := func(ws *workspace, script string) error {
		p, err := ws.Start(t.Context(), io.Discard, "sh", "-c", script)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, p.Stdout)
		return p.Wait()
	}
	first := prepare(2, 1)
	require.NoError(t, shell(first, `mkdir -p "$CLAUDE_CONFIG_DIR" && echo login > "$CLAUDE_CONFIG_DIR/.credentials.json"`))
	// a takeover: the same task for the other person, in their own sandbox, with none of the first one's login
	second := prepare(4, 1)
	require.NoError(t, shell(second, `test -r .git && test ! -e "$CLAUDE_CONFIG_DIR/.credentials.json"`))

	// one person's programs can't reach the other's home, mirror or worktree, and neither can the runner
	for _, c := range []struct {
		ws    *workspace
		other layout
		dir   string
	}{{first, u.cfg.layout(users[1]), second.Dir()}, {second, u.cfg.layout(users[0]), first.Dir()}} {
		for _, path := range []string{c.other.gitconfig(), filepath.Join(c.other.home(), ".claude", ".credentials.json"), c.other.mirror(7), c.dir, c.other.root} {
			assert.Error(t, shell(c.ws, "ls -a "+path+" && cat "+path), path)
			f, err := os.Open(path)
			if assert.Error(t, err, "the runner can't open %s either", path) {
				continue
			}
			f.Close()
		}
	}

	// the launcher acts only as the OS user the config maps the person to
	cmd := u.launcher(t.Context(), users[0], "cleanup", "--config", configPath, "--user", "4")
	cmd.Stdin = strings.NewReader(`{"repo":7,"kind":"plan","task":1,"gen":1}`)
	assert.Error(t, cmd.Run())
	reports, err := u.Workspaces()
	require.NoError(t, err)
	require.Len(t, reports, 2)
	for _, r := range reports {
		_, err := u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: r, Reason: agent.RemovalTaskDone})
		require.NoError(t, err)
	}
	reports, err = u.Workspaces()
	require.NoError(t, err)
	assert.Empty(t, reports, "each removed as its own OS user")

	// a task's app runs as its person, and a stop reaches it through sudo
	u.StartApps(t.Context())
	t.Cleanup(u.StopApps)
	l := lease(cloneURL, base, true)
	l.Task = 3
	_, _, err = u.Prepare(t.Context(), l, false)
	require.NoError(t, err)
	run := uuid.Must(uuid.NewV7()).String()
	require.NoError(t, u.StartApp(t.Context(), AppStart{Person: 2, Repo: 7, Kind: agent.WorkspaceBuild, Task: 3, Run: run, Command: []string{testAppName, "spawn"}, Dir: "."}))
	app := func() agent.AppReport {
		apps, err := u.AppReports(t.Context())
		require.NoError(t, err)
		i := slices.IndexFunc(apps, func(a agent.AppReport) bool { return a.Run == run })
		require.GreaterOrEqual(t, i, 0)
		return apps[i]
	}
	require.Eventually(t, func() bool { return len(app().Ports) == 2 }, 10*time.Second, 20*time.Millisecond, "both of its processes listen")
	ports := app().Ports
	require.NoError(t, u.StopAppRuns(t.Context(), []agent.AppStop{{Run: run, Reason: agent.AppStopDriver}}, nil))
	require.Eventually(t, func() bool { return app().State == agent.AppStopped }, 20*time.Second, 50*time.Millisecond)
	for _, port := range ports {
		assert.False(t, listening(port), "every process of the app ended")
	}

	// each person's terminal server runs as their own OS user, which the other's can't reach
	if tmux == "" {
		return
	}
	u.StartTerminals(t.Context())
	defer u.StopTerminals()
	for _, person := range []int64{2, 4} {
		l := lease(cloneURL, base, true)
		l.CredentialOwner, l.Task = person, 2
		ws, _, err := u.Prepare(t.Context(), l, false)
		require.NoError(t, err)
		w, ok := ws.(*workspace)
		require.True(t, ok)
		_, err = u.EnsureTerminalWindow(t.Context(), w.key)
		require.NoError(t, err)
	}
	cmd = exec.Command("sudo", "-n", "-u", users[0], tmux, "-S", u.cfg.layout(users[1]).terminalSocket(), "-N", "list-sessions")
	out, err := cmd.CombinedOutput()
	assert.Error(t, err, "one person's account can't reach the other's terminal server: %s", out)
}
