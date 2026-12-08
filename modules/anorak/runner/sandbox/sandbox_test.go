// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const helperEnv = "ANORAK_SANDBOX_LAUNCHER_HELPER"

// testHomeEnv gives the test's own account a home of the test's, for the account mode, in the test and its launcher,
// and testShellEnv the shell its terminals run.
const testHomeEnv, testShellEnv = "ANORAK_SANDBOX_TEST_HOME", "ANORAK_SANDBOX_TEST_SHELL"

// testStopGraceEnv sets the launcher's stop grace, so a test can make its cleanup outlast sudo's deadline.
const testStopGraceEnv = "ANORAK_SANDBOX_TEST_STOP_GRACE"

// testEngineLoginLimitEnv sets how long the launcher lets a sign-in terminal run.
const testEngineLoginLimitEnv = "ANORAK_SANDBOX_TEST_ENGINE_LOGIN_LIMIT"

// testLauncherEnv is what a launcher the test starts as the host would needs besides: the helper switch and the test's
// sandbox settings.
func testLauncherEnv() []string {
	env := []string{helperEnv + "=1"}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "ANORAK_SANDBOX_") && !strings.HasPrefix(kv, helperEnv+"=") {
			env = append(env, kv)
		}
	}
	return env
}

func useTestHome() {
	if shell := os.Getenv(testShellEnv); shell != "" {
		shellOf = func(string) string { return shell }
	}
	if home := os.Getenv(testHomeEnv); home != "" {
		lookupUser = func(name string) (*user.User, error) {
			u, err := user.Lookup(name)
			if me, meErr := user.Current(); err == nil && meErr == nil && u.Uid == me.Uid {
				account := *u
				account.HomeDir = home
				return &account, nil
			}
			return u, err
		}
	}
}

// TestMain doubles as the launcher: with helperEnv set, the test binary runs Launch on its arguments after "--".
func TestMain(m *testing.M) {
	if os.Getenv(testMCPEnv) != "" {
		serveTestMCP()
		os.Exit(0)
	}
	if os.Getenv("ANORAK_SANDBOX_STRICT") == "" {
		trustConfig = func(string) error { return nil } // tests can't make root own a file
		checkGroups = func(*user.User) error { return nil }
	}
	if os.Getenv(helperEnv) != "" {
		useTestHome()
		if grace, err := time.ParseDuration(os.Getenv(testStopGraceEnv)); err == nil {
			stopGrace = grace
		}
		if limit, err := time.ParseDuration(os.Getenv(testEngineLoginLimitEnv)); err == nil {
			engineLoginLimit = limit
		}
		reentry = func() ([]string, []string, error) { // tmux runs a window's launcher as this binary too
			exe, err := os.Executable()
			env := []string{helperEnv + "=1"}
			for _, key := range []string{testHomeEnv, testShellEnv} {
				if v := os.Getenv(key); v != "" {
					env = append(env, key+"="+v)
				}
			}
			if strict := os.Getenv("ANORAK_SANDBOX_STRICT"); strict != "" {
				env = append(env, "ANORAK_SANDBOX_STRICT="+strict)
			}
			return []string{exe, "-test.run=^$", "--"}, env, err
		}
		args := os.Args[slices.Index(os.Args, "--")+1:]
		err := Launch(context.Background(), args, os.Stdin, os.Stdout)
		if exit, ok := errors.AsType[*ExitError](err); ok {
			os.Exit(exit.Code)
		}
		if err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const testToken = "anorak-push-" + "0123456789abcdef0123456789abcdef" + "0123456789abcdef0123456789abcdef01234567"

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%v: %s", args, out)
	return strings.TrimSpace(string(out))
}

// gitServer serves a repository over smart HTTP, refusing fetches without the test token. Its content tries what a
// hostile repository can: a submodule pointing at a local path and a file that asks for a smudge filter.
func gitServer(t *testing.T) (cloneURL, base string) {
	cloneURL, base, _ = gitServerAt(t)
	return cloneURL, base
}

// gitServerAt is gitServer, also giving the served bare repository, so a test can move its branches.
func gitServerAt(t *testing.T) (cloneURL, base, bare string) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	require.NoError(t, os.Mkdir(src, 0o755))
	sh(t, src, "git", "init", "--quiet", "-b", "master")
	require.NoError(t, os.WriteFile(filepath.Join(src, "README.md"), []byte("hello\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, ".gitattributes"), []byte("*.md filter=evil\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, ".gitmodules"), []byte("[submodule \"sub\"]\n\tpath = sub\n\turl = file:///etc\n"), 0o644))
	sh(t, src, "git", "add", ".")
	sh(t, src, "git", "update-index", "--add", "--cacheinfo", "160000,1111111111111111111111111111111111111111,sub")
	sh(t, src, "git", "commit", "--quiet", "-m", "first")
	base = sh(t, src, "git", "rev-parse", "HEAD")
	sh(t, src, "git", "branch", "task/1-x")
	sh(t, root, "git", "clone", "--quiet", "--bare", src, filepath.Join(root, "repo.git"))
	backend := &cgi.Handler{Path: filepath.Join(sh(t, root, "git", "--exec-path"), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, password, ok := r.BasicAuth(); !ok || password != testToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/repo.git", base, filepath.Join(root, "repo.git")
}

// testSandbox is the sandbox with the test's own OS user standing in for person 2, and the launcher run by the test
// binary.
func testSandbox(t *testing.T, mutate func(*AdminConfig)) (*UnixUser, *AdminConfig) {
	me, err := user.Current()
	require.NoError(t, err)
	c := &AdminConfig{Users: map[string]string{"2": me.Username, "3": "nobody"}, Root: filepath.Join(t.TempDir(), "sandboxes"), Engines: map[string]string{"sh": "/bin/sh"}}
	if mutate != nil {
		mutate(c)
	}
	path := filepath.Join(t.TempDir(), "sandbox.json")
	b, err := json.Marshal(c)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, b, 0o644))
	u, err := NewUnixUser(path)
	require.NoError(t, err)
	u.KeepRecordsIn(filepath.Join(t.TempDir(), "records"))
	u.launcher = func(ctx context.Context, osUser string, args ...string) *exec.Cmd {
		if c.Mode == ModeAccount { // the host's own way, with the test binary as the launcher
			cmd := u.cfg.launcherCommand(ctx, os.Args[0], []string{"-test.run=^$", "--"}, osUser, args)
			cmd.Env = append(cmd.Env, testLauncherEnv()...)
			return cmd
		}
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), helperEnv+"=1")
		return cmd
	}
	return u, u.cfg
}

func lease(cloneURL, base string, build bool) *agent.Lease {
	l := &agent.Lease{Repo: agent.LeaseRepo{ID: 7, CloneURL: cloneURL}, Task: 1, CredentialOwner: 2, BaseSHA: base, GitToken: testToken, Mode: agent.PhasePlan}
	if build {
		l.Mode, l.Branch = agent.PhaseBuild, "task/1-x"
	}
	return l
}

func prepare(t *testing.T, u *UnixUser, l *agent.Lease) (*workspace, *runner.WorkspaceNote) {
	t.Helper()
	ws, note, err := u.Prepare(t.Context(), l, false)
	require.NoError(t, err)
	w, ok := ws.(*workspace)
	require.True(t, ok)
	return w, note
}

func TestPrepare(t *testing.T) {
	cloneURL, base := gitServer(t)
	// a hostile host config, which the sandbox must never read
	evil := filepath.Join(t.TempDir(), "evil.gitconfig")
	marker := filepath.Join(t.TempDir(), "ran")
	require.NoError(t, os.WriteFile(evil, []byte("[filter \"evil\"]\n\tsmudge = touch "+marker+"\n\trequired = true\n"), 0o644))
	t.Setenv("GIT_CONFIG_GLOBAL", evil)
	t.Setenv("GIT_CONFIG_SYSTEM", evil)
	u, c := testSandbox(t, nil)
	ws, note := prepare(t, u, lease(cloneURL, base, false))
	assert.Nil(t, note)
	l := c.layout(c.Users["2"])
	assert.Equal(t, l.workspace(7, agent.WorkspacePlan, 1), ws.Dir(), "planning reads the code in a copy of its own")
	assert.Equal(t, base, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))
	assert.FileExists(t, filepath.Join(ws.Dir(), "README.md"))
	assert.NoFileExists(t, marker, "no filter from the host's config ran")
	entries, err := os.ReadDir(filepath.Join(ws.Dir(), "sub"))
	require.NoError(t, err)
	assert.Empty(t, entries, "the submodule was not fetched")
	for _, dir := range []string{l.root, l.home(), filepath.Dir(l.mirror(7)), filepath.Join(l.root, "worktrees"), filepath.Dir(ws.Dir())} {
		fi, err := os.Stat(dir)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm(), dir)
	}

	// a hook planted in the mirror doesn't run; what an agent left in the planning copy goes, as the copy starts over
	hooks := filepath.Join(l.mirror(7), "hooks")
	require.NoError(t, os.MkdirAll(hooks, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "left.txt"), []byte("x"), 0o644))
	ws, _ = prepare(t, u, lease(cloneURL, base, false))
	assert.NoFileExists(t, filepath.Join(ws.Dir(), "left.txt"))

	// building goes in the task's own folder, on its branch
	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	assert.Equal(t, l.workspace(7, agent.WorkspaceBuild, 1), ws.Dir())
	assert.NoFileExists(t, filepath.Join(ws.Dir(), "left.txt"))
	assert.Equal(t, "task/1-x", sh(t, ws.Dir(), "git", "rev-parse", "--abbrev-ref", "HEAD"))
	assert.NoFileExists(t, marker, "no hook ran")

	// what an agent leaves in the mirror's config takes no effect; a .git pointing elsewhere is quarantined, as it is,
	// and the next attempt gets a new folder
	f, err := os.OpenFile(filepath.Join(l.mirror(7), "config"), os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("[include]\n\tpath = " + evil + "\n[protocol \"ext\"]\n\tallow = always\n[url \"ext::touch " + marker + "\"]\n\tinsteadOf = " + cloneURL + "\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	elsewhere := filepath.Join(t.TempDir(), "elsewhere.git")
	sh(t, t.TempDir(), "git", "init", "--quiet", "--bare", elsewhere)
	require.NoError(t, os.WriteFile(filepath.Join(elsewhere, "config"), []byte("[core]\n\tbare = false\n[include]\n\tpath = "+evil+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".git"), []byte("gitdir: "+elsewhere+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "work.txt"), []byte("mine"), 0o644))
	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	assert.NoFileExists(t, marker, "no filter or remote helper ran")
	assert.Equal(t, base, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))
	assert.NoFileExists(t, filepath.Join(ws.Dir(), "work.txt"))
	damaged, err := filepath.Glob(filepath.Join(l.root, "worktrees", ".damaged", "7-1-*", "work.txt"))
	require.NoError(t, err)
	assert.Len(t, damaged, 1, "the damaged folder is kept as it was")
	records, err := filepath.Glob(filepath.Join(u.records.dir, "damaged-*.json"))
	require.NoError(t, err)
	assert.Len(t, records, 1)

	// the launcher refuses a symlink in the sandbox, which would lead it elsewhere
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "1"), []byte("keep"), 0o644))
	require.NoError(t, os.RemoveAll(filepath.Dir(ws.Dir())))
	require.NoError(t, os.Symlink(outside, filepath.Dir(ws.Dir())))
	_, _, err = u.Prepare(t.Context(), lease(cloneURL, base, false), false)
	assert.ErrorContains(t, err, "not a directory of the sandbox")
	reports, err := u.Workspaces()
	require.NoError(t, err)
	for _, r := range reports {
		_, err := u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: r, Reason: agent.RemovalTaskDone})
		assert.Error(t, err)
	}
	assert.FileExists(t, filepath.Join(outside, "1"), "untouched")
	require.NoError(t, os.Remove(filepath.Dir(ws.Dir())))

	// without the token, nothing is fetched
	noToken := lease(cloneURL, base, false)
	noToken.GitToken = "wrong"
	_, _, err = u.Prepare(t.Context(), noToken, false)
	assert.Error(t, err)

	ws, _ = prepare(t, u, lease(cloneURL, base, false))
	reports, err = u.Workspaces()
	require.NoError(t, err)
	for _, r := range reports {
		_, err := u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: r, Reason: agent.RemovalTaskDone})
		require.NoError(t, err)
	}
	assert.NoDirExists(t, ws.Dir())
}

func TestExec(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	l0 := lease(cloneURL, base, false)
	l0.Author = &agent.LeaseAuthor{Name: "Ann Lee", Email: "2+ann@noreply.test"}
	ws, _ := prepare(t, u, l0)
	t.Setenv("ANORAK_RUNNER_ONLY", "secret of the runner")
	var stderr strings.Builder
	p, err := ws.Start(t.Context(), &stderr, "sh", "-c", `read line; echo "got $line"; pwd; env; git -c user.name=x -c user.email=x@x var GIT_AUTHOR_IDENT; git -c user.name=x var GIT_COMMITTER_IDENT; echo oops >&2`)
	require.NoError(t, err)
	_, err = io.WriteString(p.Stdin, "hello\n")
	require.NoError(t, err)
	out, err := io.ReadAll(p.Stdout)
	require.NoError(t, err)
	require.NoError(t, p.Wait())
	got := string(out)
	l := c.layout(c.Users["2"])
	assert.Contains(t, got, "got hello")
	assert.Contains(t, got, ws.Dir()+"\n")
	assert.Contains(t, got, "HOME="+l.home()+"\n")
	assert.Contains(t, got, "ANORAK_GIT_TOKEN="+testToken+"\n")
	assert.Contains(t, got, "GIT_CONFIG_NOSYSTEM=1\n")
	assert.Equal(t, 2, strings.Count(got, "\nAnn Lee <2+ann@noreply.test> "), "the driver authors and commits, over any user.* setting")
	assert.NotContains(t, got, "ANORAK_RUNNER_ONLY", "nothing of the runner's environment")
	assert.Equal(t, "oops\n", stderr.String(), "standard error goes where the runner says, until Wait returns")

	// only the admin's engines, only in a worktree, only as the mapped OS user
	launch := func(args ...string) error {
		cmd := u.launcher(t.Context(), "", args...)
		cmd.Stdin = strings.NewReader("{}\n")
		return cmd.Run()
	}
	require.NoError(t, launch("exec", "--config", u.configPath, "--user", "2", "--dir", ws.Dir(), "--exec", strings.Repeat("ab", 16), "--runner-pid", strconv.Itoa(os.Getpid()), "--", "sh", "-c", "true"))
	assert.Error(t, launch("exec", "--config", u.configPath, "--user", "2", "--dir", ws.Dir(), "--runner-pid", strconv.Itoa(os.Getpid()), "--", "sh", "-c", "true"), "an execution ID is needed")
	assert.Error(t, launch("exec", "--config", u.configPath, "--user", "2", "--dir", ws.Dir(), "--runner-pid", strconv.Itoa(os.Getpid()), "--", "bash"))
	assert.Error(t, launch("exec", "--config", u.configPath, "--user", "2", "--dir", l.home(), "--runner-pid", strconv.Itoa(os.Getpid()), "--", "sh", "-c", "true"))
	assert.Error(t, launch("exec", "--config", u.configPath, "--user", "3", "--dir", ws.Dir(), "--runner-pid", strconv.Itoa(os.Getpid()), "--", "sh", "-c", "true"))
	linked := filepath.Join(l.root, "worktrees", "8")
	require.NoError(t, os.Symlink(filepath.Dir(ws.Dir()), linked))
	assert.Error(t, launch("exec", "--config", u.configPath, "--user", "2", "--dir", filepath.Join(linked, filepath.Base(ws.Dir())), "--runner-pid", strconv.Itoa(os.Getpid()), "--", "sh", "-c", "true"))
}

// TestRunEngine runs an engine's program as the person outside any workspace, as a sign-in check does: in their home,
// with the engine's environment but no git credential, its standard output kept and its standard error dropped, an
// error exit answered with what it wrote, and only for the admin's engines and people.
func TestRunEngine(t *testing.T) {
	u, c := testSandbox(t, nil)
	l := c.layout(c.Users["2"])
	t.Setenv("ANORAK_RUNNER_ONLY", "secret of the runner")
	out, err := u.RunEngine(t.Context(), 2, "sh", false, "-c", `pwd; env; echo oops >&2`)
	require.NoError(t, err)
	got := string(out)
	assert.Contains(t, got, l.home()+"\n")
	assert.Contains(t, got, "HOME="+l.home()+"\n")
	assert.NotContains(t, got, "ANORAK_GIT_TOKEN")
	assert.NotContains(t, got, "ANORAK_RUNNER_ONLY", "nothing of the runner's environment")
	assert.NotContains(t, got, "oops")
	out, err = u.RunEngine(t.Context(), 2, "sh", false, "-c", `echo '{"loggedIn":false}'; exit 3`)
	assert.Error(t, err)
	assert.Equal(t, "{\"loggedIn\":false}\n", string(out))
	_, err = u.RunEngine(t.Context(), 2, "bash", false)
	assert.Error(t, err, "only the admin's engines")
	_, err = u.RunEngine(t.Context(), 5, "sh", false, "-c", "true")
	assert.Error(t, err, "only the people it maps")
	assert.Equal(t, []string{"sh"}, u.Engines())
	out, err = u.RunEngine(t.Context(), 2, "sh", false, "-c", `head -c 1000000 /dev/zero | tr '\0' x`)
	require.NoError(t, err)
	assert.Len(t, out, 64*1024, "the head of a noisy check, the rest dropped")
	out, err = u.RunEngine(t.Context(), 2, "sh", true, "-c", `echo out; echo "Logged in" >&2`)
	require.NoError(t, err)
	assert.Equal(t, "Logged in\n", string(out), "a program that answers on its standard error")
	out, err = u.RunEngine(t.Context(), 2, "sh", true, "-c", `echo "Not logged in" >&2; exit 1`)
	assert.Error(t, err)
	assert.Equal(t, "Not logged in\n", string(out), "also when it fails")
}

// TestStartReview runs an engine for a background memory review as the person, in a new empty folder of the sandbox's
// own that goes when it ends, with its standard input and output the runner's and no git credential.
func TestStartReview(t *testing.T) {
	u, c := testSandbox(t, nil)
	l := c.layout(c.Users["2"])
	t.Setenv("ANORAK_RUNNER_ONLY", "secret of the runner")
	p, err := u.StartReview(t.Context(), 2, io.Discard, "sh", "-c", `pwd; ls -A | wc -l; env; read line; echo "got $line"`)
	require.NoError(t, err)
	_, err = io.WriteString(p.Stdin, "hello\n")
	require.NoError(t, err)
	out, err := io.ReadAll(p.Stdout)
	require.NoError(t, err)
	require.NoError(t, p.Wait())
	got := string(out)
	dir, _, _ := strings.Cut(got, "\n")
	assert.Equal(t, filepath.Join(l.root, "reviews"), filepath.Dir(dir))
	assert.Contains(t, got, "\n0\n", "an empty folder")
	assert.Contains(t, got, "got hello\n")
	assert.NotContains(t, got, "ANORAK_GIT_TOKEN")
	assert.NotContains(t, got, "ANORAK_RUNNER_ONLY")
	assert.NoDirExists(t, dir, "it goes with the review")
	_, err = u.StartReview(t.Context(), 5, io.Discard, "sh", "-c", "true")
	assert.Error(t, err, "only the people it maps")
	stale, fresh := filepath.Join(l.root, "reviews", strings.Repeat("a", 32)), filepath.Join(l.root, "reviews", strings.Repeat("b", 32))
	require.NoError(t, os.MkdirAll(stale, 0o700))
	require.NoError(t, os.MkdirAll(fresh, 0o700))
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(stale, old, old))
	p, err = u.StartReview(t.Context(), 2, io.Discard, "sh", "-c", "true")
	require.NoError(t, err)
	require.NoError(t, p.Wait())
	assert.NoDirExists(t, stale, "a killed launcher's folder is swept")
	assert.DirExists(t, fresh, "one that may still run stays")
	p, err = u.StartReview(t.Context(), 2, io.Discard, "bash")
	require.NoError(t, err)
	assert.Error(t, p.Wait(), "only the admin's engines")
}

// TestProcessTree ends a program with what it started, also what left its process group, when it is stopped and when
// the runner goes.
func TestProcessTree(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, func(c *AdminConfig) { c.Engines["setsid"] = "/usr/bin/setsid" })
	ws, _ := prepare(t, u, lease(cloneURL, base, false))
	gone := func(pid int) bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }
	escaped := func(stdout io.Reader) int {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		require.NoError(t, err)
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		require.NoError(t, err)
		require.False(t, gone(pid))
		return pid
	}
	// the escaped process reports its own pid, since setsid may fork
	script := `setsid sh -c 'echo $$; exec sleep 300' & sleep 300`

	t.Run("Stopped", func(t *testing.T) {
		p, err := ws.Start(t.Context(), io.Discard, "sh", "-c", script)
		require.NoError(t, err)
		pid := escaped(p.Stdout)
		require.NoError(t, p.Stop())
		_ = p.Wait()
		assert.Eventually(t, func() bool { return gone(pid) }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("EngineCheck", func(t *testing.T) {
		// what a check leaves behind holding its output open neither holds it up nor outlives it
		started := time.Now()
		// the escaped process says its pid, then leaves a file the check waits for, so the order never depends on timing
		out, err := u.RunEngine(t.Context(), 2, "sh", false, "-c", `rm -f escaped; setsid sh -c 'echo $$; echo $$ >escaped; exec sleep 300' & while [ ! -s escaped ]; do sleep 0.01; done; echo done`)
		require.NoError(t, err)
		assert.Less(t, time.Since(started), 10*time.Second)
		fields := strings.Fields(string(out))
		require.Equal(t, []string{"done"}, fields[1:])
		pid, err := strconv.Atoi(fields[0])
		require.NoError(t, err)
		assert.Eventually(t, func() bool { return gone(pid) }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("RunnerGone", func(t *testing.T) {
		fakeRunner := exec.Command("sleep", "300")
		require.NoError(t, fakeRunner.Start())
		cmd := u.launcher(t.Context(), "", "exec", "--config", u.configPath, "--user", "2", "--dir", ws.Dir(), "--exec", strings.Repeat("cd", 16), "--runner-pid", strconv.Itoa(fakeRunner.Process.Pid), "--", "sh", "-c", script)
		cmd.Stdin = strings.NewReader("{}\n")
		stdout, err := cmd.StdoutPipe()
		require.NoError(t, err)
		require.NoError(t, cmd.Start())
		pid := escaped(stdout)
		require.NoError(t, fakeRunner.Process.Kill())
		_ = fakeRunner.Wait()
		_ = cmd.Wait()
		assert.Eventually(t, func() bool { return gone(pid) }, 5*time.Second, 10*time.Millisecond)
	})
}

// TestPeople reads the admin's config on every report, so removing a person stops their being reported at once, with
// each account's UID as it is now, -1 for one that can't be resolved, and an unreadable config fails.
func TestPeople(t *testing.T) {
	u, c := testSandbox(t, nil)
	uidOf := func(name string) int {
		account, err := user.Lookup(name)
		require.NoError(t, err)
		uid, err := strconv.Atoi(account.Uid)
		require.NoError(t, err)
		return uid
	}
	people, err := u.People()
	require.NoError(t, err)
	assert.Equal(t, []agent.HostUser{{ID: 2, OSUser: c.Users["2"], UID: uidOf(c.Users["2"])}, {ID: 3, OSUser: "nobody", UID: uidOf("nobody")}}, people)
	restore := test.MockVariableValue(&lookupUser, func(name string) (*user.User, error) {
		if name == "nobody" {
			return nil, user.UnknownUserError(name)
		}
		return user.Lookup(name)
	})
	people, err = u.People()
	restore()
	require.NoError(t, err)
	assert.Equal(t, -1, people[1].UID, "an account gone is reported, without a UID")
	delete(c.Users, "3")
	b, err := json.Marshal(c)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(u.configPath, b, 0o644))
	people, err = u.People()
	require.NoError(t, err)
	assert.Equal(t, []agent.HostUser{{ID: 2, OSUser: c.Users["2"], UID: uidOf(c.Users["2"])}}, people)
	require.NoError(t, os.WriteFile(u.configPath, []byte("{"), 0o644))
	_, err = u.People()
	assert.Error(t, err)
}

func TestAdminConfig(t *testing.T) {
	write := func(c string) string {
		path := filepath.Join(t.TempDir(), "sandbox.json")
		require.NoError(t, os.WriteFile(path, []byte(c), 0o644))
		return path
	}
	for name, c := range map[string]string{
		"relative root":   `{"root": "sandboxes"}`,
		"slash root":      `{"root": "/"}`,
		"bad user":        `{"root": "/srv/s", "users": {"2": "Bad User"}}`,
		"bad id":          `{"root": "/srv/s", "users": {"x": "tj"}}`,
		"relative engine": `{"root": "/srv/s", "engines": {"claude": "claude"}}`,
		"shared OS user":  `{"root": "/srv/s", "users": {"2": "tj", "3": "tj"}}`,
		"zero id":         `{"root": "/srv/s", "users": {"0": "tj"}}`,
		"two accounts":    `{"mode": "account", "users": {"2": "root", "3": "nobody"}}`,
		"root account":    `{"mode": "account", "users": {"2": "root"}}`,
		"unknown mode":    `{"mode": "shared", "root": "/srv/s"}`,
		"own engine env":  `{"root": "/srv/s", "engine_env": {"CODEX_HOME": "/srv/codex"}}`,
		"other variable":  `{"mode": "account", "users": {"2": "nobody"}, "engine_env": {"PATH": "/bin"}}`,
		"relative home":   `{"mode": "account", "users": {"2": "nobody"}, "engine_env": {"CODEX_HOME": "codex"}}`,
	} {
		_, err := LoadAdminConfig(write(c))
		assert.Error(t, err, name)
	}
	if os.Getuid() != 0 {
		assert.ErrorContains(t, rootOwned(write(`{"root": "/srv/s"}`)), "must belong to root")
	}
	me, err := user.Current()
	require.NoError(t, err)
	if groups, err := os.Getgroups(); err == nil && slices.ContainsFunc(groups, func(g int) bool { return strconv.Itoa(g) != me.Gid }) {
		assert.ErrorContains(t, onlyOwnGroup(me), "may have no group but its own")
	}
}

// TestAccountMode runs the one person as the account as it is, as the built-in agent host does: its home, which the
// sandbox never changes, its logins and git config, its groups, and Anorak's folders in ~/.anorak.
func TestAccountMode(t *testing.T) {
	cloneURL, base := gitServer(t)
	me, err := user.Current()
	require.NoError(t, err)
	home := t.TempDir()
	require.NoError(t, os.Chmod(home, 0o751))
	marker := filepath.Join(t.TempDir(), "ran")
	// the account's own config, which the git the sandbox runs never reads: the test repo asks for this filter
	ownConfig := "[user]\n\tname = me\n[filter \"evil\"]\n\tsmudge = touch " + marker + "\n\trequired = true\n"
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(ownConfig), 0o644))
	t.Setenv(testHomeEnv, home)
	defer test.MockVariableValue(&lookupUser)()
	useTestHome()

	u, c := testSandbox(t, func(c *AdminConfig) {
		c.Mode, c.Root, c.Users = ModeAccount, "", map[string]string{"2": me.Username}
		c.EngineEnv = map[string]string{"CODEX_HOME": home + "/codex-home"}
	})
	la := lease(cloneURL, base, false)
	la.Author = &agent.LeaseAuthor{Name: "Ann Lee", Email: "2+ann@noreply.test"}
	ws, _ := prepare(t, u, la)
	l := c.layout(me.Username)
	assert.Equal(t, filepath.Join(home, ".anorak", "worktrees", "7", "plan-1"), ws.Dir())
	assert.Equal(t, home, l.home())
	fi, err := os.Stat(home)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o751), fi.Mode().Perm(), "the account's home stays as it was")
	for _, dir := range []string{l.root, filepath.Dir(l.mirror(7)), filepath.Join(l.root, "worktrees")} {
		fi, err := os.Stat(dir)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm(), dir)
	}
	b, err := os.ReadFile(filepath.Join(home, ".gitconfig"))
	require.NoError(t, err)
	assert.Equal(t, ownConfig, string(b), "the account's git config stays its own")
	assert.NoFileExists(t, marker, "the git the sandbox runs keeps its own config")
	assert.FileExists(t, filepath.Join(home, ".anorak", "gitconfig"))

	p, err := ws.Start(t.Context(), io.Discard, "sh", "-c", "env; git config user.name; git var GIT_AUTHOR_IDENT; git ls-remote "+cloneURL+" >/dev/null && echo fetched")
	require.NoError(t, err)
	out, err := io.ReadAll(p.Stdout)
	require.NoError(t, err)
	require.NoError(t, p.Wait())
	assert.Contains(t, string(out), "HOME="+home+"\n")
	assert.Contains(t, string(out), "\nme\n", "an engine's git uses the account's own config")
	assert.Contains(t, string(out), "\nAnn Lee <2+ann@noreply.test> ", "and commits as the driver, whatever its user.name says")
	assert.Contains(t, string(out), "\nfetched\n", "with the lease's token, from the sandbox's credential helper")
	assert.NotContains(t, string(out), "GIT_ASKPASS")
	assert.NotContains(t, string(out), "GIT_CONFIG_GLOBAL")
	assert.NotContains(t, string(out), "GIT_CONFIG_NOSYSTEM")
	assert.NotContains(t, string(out), "CLAUDE_CONFIG_DIR", "the engines find the account's own logins")
	assert.Contains(t, string(out), "CODEX_HOME="+home+"/codex-home\n", "where the account's login shell keeps Codex's")

	other, err := c.sandboxOf("root")
	require.NoError(t, err)
	assert.Equal(t, "/root/.anorak", other.root, "an account a record names has its own ~/.anorak, not the mapped one's")

	env := strings.Join(l.terminalEnv(c, me.Username, "xterm", "/bin/sh"), "\n")
	assert.Contains(t, env, "HOME="+home)
	assert.NotContains(t, env, "GIT_CONFIG", "a terminal uses the account's own git config")

	defer test.MockVariableValue(&checkGroups, func(*user.User) error { return errors.New("other groups") })()
	assert.NoError(t, runningAs(c, me.Username), "the account keeps its groups")
	assert.Error(t, runningAs(&AdminConfig{}, me.Username))
}

// TestKeptLayout refuses a host whose records were made with another mode or root of the sandbox, which they follow.
func TestKeptLayout(t *testing.T) {
	u, c := testSandbox(t, nil)
	_, err := u.Reconcile(t.Context())
	require.NoError(t, err)
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err, "the same layout again")
	c.Root = filepath.Join(t.TempDir(), "elsewhere")
	_, err = u.Reconcile(t.Context())
	assert.ErrorContains(t, err, "retire the host")
}

// TestOwnAccountLauncher starts the launcher directly when the account mode maps the account the host runs as, and
// with sudo otherwise.
func TestOwnAccountLauncher(t *testing.T) {
	me, err := user.Current()
	require.NoError(t, err)
	t.Setenv(testHomeEnv, t.TempDir())
	defer test.MockVariableValue(&lookupUser)()
	useTestHome()
	start := func(c *AdminConfig, osUser string) string {
		path := filepath.Join(t.TempDir(), "sandbox.json")
		b, err := json.Marshal(c)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, b, 0o644))
		u, err := NewUnixUser(path)
		require.NoError(t, err)
		return filepath.Base(u.launcher(t.Context(), osUser, "probe").Path)
	}
	account := &AdminConfig{Mode: ModeAccount, Users: map[string]string{"2": me.Username}, Path: "/opt/tools/bin:/usr/bin"}
	exe, err := os.Executable()
	require.NoError(t, err)
	assert.Equal(t, filepath.Base(exe), start(account, me.Username), "its own account: no sudo")
	direct := account.launcherCommand(t.Context(), exe, nil, me.Username, nil)
	assert.Contains(t, direct.Env, "PATH=/opt/tools/bin:/usr/bin", "the config's PATH, as sudo's secure_path would")
	assert.Len(t, direct.Env, 5, "nothing of the host's environment")
	assert.Equal(t, "sudo", start(account, "nobody"), "an account a record names that isn't its own")
	assert.Equal(t, "sudo", start(&AdminConfig{Users: map[string]string{"2": me.Username}, Root: t.TempDir()}, me.Username), "separate sandboxes keep sudo")
}

// TestAccountModeDirectLauncher runs the launcher as the host does for its own account: with the config's PATH, not the
// host's, and never killed while it ends what it started, also past the deadline sudo has.
func TestAccountModeDirectLauncher(t *testing.T) {
	cloneURL, base := gitServer(t)
	me, err := user.Current()
	require.NoError(t, err)
	t.Setenv(testHomeEnv, t.TempDir())
	t.Setenv(testStopGraceEnv, (2*stopGrace + time.Second).String())
	marker := filepath.Join(t.TempDir(), "wrapped")
	wrappers := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(wrappers, "git"), []byte("#!/bin/sh\ntouch "+marker+"\nexec /usr/bin/git \"$@\"\n"), 0o755))
	t.Setenv("PATH", wrappers+":"+os.Getenv("PATH"))
	defer test.MockVariableValue(&lookupUser)()
	useTestHome()

	u, _ := testSandbox(t, func(c *AdminConfig) { c.Mode, c.Root, c.Users = ModeAccount, "", map[string]string{"2": me.Username} })
	ws, _ := prepare(t, u, lease(cloneURL, base, false))
	assert.NoFileExists(t, marker, "the launcher's git is on the config's PATH, not the host's")

	ctx, cancel := context.WithCancel(t.Context())
	p, err := ws.Start(ctx, io.Discard, "sh", "-c", `setsid sh -c 'trap "" TERM; echo $$; exec sleep 300' & trap "" TERM; wait`)
	require.NoError(t, err)
	line, err := bufio.NewReader(p.Stdout).ReadString('\n')
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	require.NoError(t, err)
	cancel()
	_ = p.Wait()
	assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "ended before the launcher let go")
}

// TestMirrorConfigOrigin names the server's repository as origin, which writers without a clone URL keep.
func TestMirrorConfigOrigin(t *testing.T) {
	mirror := t.TempDir()
	get := func() string {
		out, _ := exec.Command("git", "config", "--file", filepath.Join(mirror, "config"), "--get", "remote.origin.url").Output()
		return strings.TrimSpace(string(out))
	}
	const origin = "http://anorak.test:3000/sub/owner/repo.git"
	require.NoError(t, os.WriteFile(filepath.Join(mirror, "config"), []byte(preparedMirrorConfig(origin)), 0o600))
	assert.Equal(t, origin, get())
	require.NoError(t, os.WriteFile(filepath.Join(mirror, "config"), []byte(keptMirrorConfig(mirror)), 0o600))
	assert.Equal(t, origin, get())
	require.NoError(t, os.WriteFile(filepath.Join(mirror, "config"), []byte(preparedMirrorConfig("http://user:pw@elsewhere/x.git")), 0o600))
	assert.Equal(t, mirrorConfig, keptMirrorConfig(mirror), "an origin with credentials isn't kept")
}

// TestAuthorEnv: the engines' environment names a usable author as author and committer, and nothing for none or one
// git can't take.
func TestAuthorEnv(t *testing.T) {
	assert.Equal(t, []string{"GIT_AUTHOR_NAME=Ann Lee", "GIT_AUTHOR_EMAIL=2+ann@noreply.test", "GIT_COMMITTER_NAME=Ann Lee", "GIT_COMMITTER_EMAIL=2+ann@noreply.test"},
		authorEnv(&agent.LeaseAuthor{Name: "Ann Lee", Email: "2+ann@noreply.test"}))
	for _, a := range []*agent.LeaseAuthor{nil, {Name: "Ann\x00", Email: "e"}, {Name: "Ann\nLee", Email: "e"}, {Name: "<Ann>", Email: "e"}, {Email: "e"}, {Name: strings.Repeat("a", agent.MaxAuthorBytes+1), Email: "e"}, {Name: ",", Email: "e"}} {
		assert.Empty(t, authorEnv(a), "%+v", a)
	}
	env := layout{root: "/sandbox"}.engineEnv(&AdminConfig{}, "u", &ExecHeader{})
	assert.False(t, slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "GIT_AUTHOR_") }), "a review or a sign-in names nobody")
}

// TestCredentialHelper hands the lease's tokens to git for the server's own URL only: the push token for the task's
// repository, the read token for the instance's others, and nothing for any other host, scheme or path.
func TestCredentialHelper(t *testing.T) {
	helper := filepath.Join(t.TempDir(), "credential")
	require.NoError(t, os.WriteFile(helper, []byte(credentialHelperScript), 0o700))
	env := layout{root: "/sandbox"}.credentialEnv(&ExecHeader{Token: "push", ReadToken: "read", CloneURL: "http://anorak.test:3000/sub/owner/repo.git", PushRepos: []string{"owner/repo-ci", "owner/bad name"}})
	assert.Contains(t, env, "GIT_CONFIG_KEY_2=credential.http://anorak.test:3000/sub/.helper", "under the instance's URL only")
	assert.Contains(t, env, "GIT_CONFIG_VALUE_2=!'/sandbox/run/credential'")
	assert.Contains(t, env, "GIT_CONFIG_KEY_3=http.http://anorak.test:3000/sub/.followRedirects")
	assert.Contains(t, env, "GITEA_INSTANCE_URL=http://anorak.test:3000/sub", "tea's login")
	assert.Contains(t, env, "GITEA_TOKEN=push")
	assert.Equal(t, `'it'\''s here'`, shellQuote("it's here"))
	ask := func(protocol, host, path string) string {
		cmd := exec.Command(helper, "get")
		cmd.Env, cmd.Stdin = env, strings.NewReader("protocol="+protocol+"\nhost="+host+"\npath="+path+"\n\n")
		out, err := cmd.Output()
		require.NoError(t, err)
		return string(out)
	}
	assert.Equal(t, "username=anorak\npassword=push\n", ask("http", "anorak.test:3000", "sub/owner/repo.git"))
	assert.Equal(t, "username=anorak\npassword=push\n", ask("http", "anorak.test:3000", "sub/owner/repo"))
	assert.Equal(t, "username=anorak\npassword=read\n", ask("http", "anorak.test:3000", "sub/other/lib.git"))
	assert.Equal(t, "username=anorak\npassword=push\n", ask("http", "anorak.test:3000", "sub/owner/repo-ci.git"), "a linked pipeline repository")
	assert.Equal(t, "username=anorak\npassword=read\n", ask("http", "anorak.test:3000", "sub/owner/repo-ci-other.git"))
	assert.Contains(t, env, "ANORAK_GIT_PUSH_REPOS=owner/repo-ci", "a name a shell would split is left out")
	assert.Empty(t, ask("https", "github.com", "owner/repo.git"), "another host")
	assert.Empty(t, ask("https", "anorak.test:3000", "sub/owner/repo.git"), "another scheme")
	assert.Empty(t, ask("http", "anorak.test:3000", "elsewhere/x.git"), "outside the instance's path")
	assert.Empty(t, layout{}.credentialEnv(&ExecHeader{Token: "push", CloneURL: "ssh://git@anorak.test/o/r.git"}), "only HTTP")
}

// TestEngineGitCredentials runs real git as an engine does, in a home with spaces in its path, against an instance
// under a subpath: the task's repository is fetched with the push token through the helper, and a redirect to elsewhere
// on the same host is never followed with it.
func TestEngineGitCredentials(t *testing.T) {
	_, _, root := gitServerAt(t)
	backend := &cgi.Handler{Path: filepath.Join(sh(t, root, "git", "--exec-path"), "git-http-backend"), Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(root), "GIT_HTTP_EXPORT_ALL=1"}}
	var redirectedWithAuth atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/elsewhere/") {
			if r.Header.Get("Authorization") != "" {
				redirectedWithAuth.Store(true)
			}
			http.NotFound(w, r)
			return
		}
		if _, password, ok := r.BasicAuth(); !ok || password != testToken {
			w.Header().Set("WWW-Authenticate", `Basic realm="t"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if rest, moved := strings.CutPrefix(r.URL.Path, "/sub/moved.git/"); moved { // once authenticated, as a hostile app beside it might
			http.Redirect(w, r, "/elsewhere/repo.git/"+rest+"?"+r.URL.RawQuery, http.StatusFound)
			return
		}
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/sub")
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	sandbox := filepath.Join(t.TempDir(), "a home", ".anorak")
	l := layout{root: sandbox}
	require.NoError(t, os.MkdirAll(filepath.Dir(l.credentialHelper()), 0o700))
	require.NoError(t, os.WriteFile(l.credentialHelper(), []byte(credentialHelperScript), 0o700))
	git := func(url string) error {
		env := append(l.credentialEnv(&ExecHeader{Token: testToken, ReadToken: testToken, CloneURL: srv.URL + "/sub/repo.git"}),
			"HOME="+t.TempDir(), "PATH="+os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
		cmd := exec.Command("git", "ls-remote", url)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
	require.NoError(t, git(srv.URL+"/sub/repo.git"), "the task's repository, through the helper")
	assert.Error(t, git(srv.URL+"/sub/moved.git"), "a redirect isn't followed")
	assert.False(t, redirectedWithAuth.Load(), "no token went where it led")
}
