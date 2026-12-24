// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"context"
	"errors"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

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

// testGeminiDirEnv is where the test and its launcher find Gemini CLI's system settings.
const testGeminiDirEnv = "ANORAK_SANDBOX_TEST_GEMINI_DIR"

// testProcRootEnv is the process table the test and its launcher read instead of /proc.
const testProcRootEnv = "ANORAK_SANDBOX_TEST_PROC"

// testCPUInfoEnv is the processor features the test and its launcher read, as the test host's may lack PCLMUL.
const testCPUInfoEnv = "ANORAK_SANDBOX_TEST_CPUINFO"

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
	if filepath.Base(os.Args[0]) == testAppName {
		serveTestApp(os.Args[1:])
		os.Exit(0)
	}
	if os.Getenv(testMCPEnv) != "" {
		serveTestMCP()
		os.Exit(0)
	}
	if os.Getenv("ANORAK_SANDBOX_STRICT") == "" {
		trustConfig = func(string) error { return nil } // tests can't make root own a file
		rootOnly = func(string) error { return nil }
		checkGroups = func(*user.User) error { return nil }
	}
	geminiSystemDir = filepath.Join(os.TempDir(), "anorak-test-no-gemini-cli") // never the host's
	if dir := os.Getenv(testGeminiDirEnv); dir != "" {
		geminiSystemDir = dir
	}
	if file := os.Getenv(testCPUInfoEnv); file != "" {
		cpuInfo = file
	}
	if dir := os.Getenv(testProcRootEnv); dir != "" {
		setTestProcRoot(dir)
	}
	if os.Getenv(helperEnv) != "" {
		useTestHome()
		if grace, err := time.ParseDuration(os.Getenv(testStopGraceEnv)); err == nil {
			stopGrace = grace
		}
		if grace, err := time.ParseDuration(os.Getenv(testAppGraceEnv)); err == nil {
			appStopGrace = grace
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

// pushTo commits a new file on the served repository's branch, as another driver would, and returns the commit.
func pushTo(t *testing.T, bare, branch, file string) string {
	clone := t.TempDir()
	sh(t, clone, "git", "clone", "--quiet", "--branch", branch, bare, ".")
	require.NoError(t, os.WriteFile(filepath.Join(clone, file), []byte(file), 0o644))
	sh(t, clone, "git", "add", file)
	sh(t, clone, "git", "commit", "--quiet", "-m", file)
	sh(t, clone, "git", "push", "--quiet", "origin", branch)
	return sh(t, clone, "git", "rev-parse", "HEAD")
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
