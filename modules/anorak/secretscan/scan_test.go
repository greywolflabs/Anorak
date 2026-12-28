// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package secretscan

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	git.RunGitTests(m)
}

// fake keys are put together at run time, so no file holds one whole
func fake(parts ...string) string { return strings.Join(parts, "") }

var (
	fakeGitHub  = fake("gh", "p_", strings.Repeat("a1B2", 9))
	fakeAWS     = fake("AK", "IA", "ABCDEFGHIJ234567")
	fakePrivate = fake("-----BEGIN ", "OPENSSH ", "PRIVATE KEY-----")
)

func TestMatchLine(t *testing.T) {
	for line, want := range map[string]string{
		"token = " + fakeGitHub: "github-token",
		"key: " + fakeAWS:       "aws-access-key",
		fakePrivate:             "private-key",
		fake("export AWS_SECRET_ACCESS_KEY=", strings.Repeat("aB3/", 10)):                           "aws-secret-key",
		fake("gl", "pat-", strings.Repeat("x", 20)):                                                 "gitlab-token",
		fake("xo", "xb-", "12345-abcdefghij"):                                                       "slack-token",
		fake("sk", "_live_", strings.Repeat("a1", 12)):                                              "stripe-key",
		fake("AI", "za", strings.Repeat("b", 35)):                                                   "google-api-key",
		fake("sk-ant-", "api03-", strings.Repeat("Z", 80)):                                          "anthropic-key",
		fake("n", "pm_", strings.Repeat("c", 36)):                                                   "npm-token",
		fake("Aws_SeCrEt_Access_Key = ", strings.Repeat("aB3/", 10)):                                "aws-secret-key",
		fake("https://hooks.", "slack.com/services/T0123ABCD/B0123ABCD/", strings.Repeat("aB", 12)): "slack-webhook",
		fake("GOC", "SPX-", strings.Repeat("a", 28)):                                                "google-oauth-secret",
		fake("sk-", "proj-", strings.Repeat("a", 48)):                                               "openai-key",
		fake("py", "pi-", "AgEIcHlwaS5vcmc", strings.Repeat("x", 50)):                               "pypi-token",
		fake("hf", "_", strings.Repeat("a", 34)):                                                    "huggingface-token",
		fake("do", "p_v1_", strings.Repeat("a", 64)):                                                "digitalocean-token",
		fake("shp", "at_", strings.Repeat("a", 32)):                                                 "shopify-token",
		fake("SG", ".", strings.Repeat("a", 22), ".", strings.Repeat("b", 43)):                      "sendgrid-key",
		fake("S", "K", strings.Repeat("a", 32)):                                                     "twilio-key",
		fake("AccountKey", "=", strings.Repeat("a", 86), "=="):                                      "azure-storage-key",
		fake("https://discord.com/api/", "webhooks/123456/", strings.Repeat("a", 60)):               "discord-webhook",
		fake("hf", "_short"):                         "",
		fake("S", "K", strings.Repeat("g", 32)):      "",
		fake("sk-", "proj-", "short"):                "",
		fake("do", "p_v1_", strings.Repeat("z", 64)): "",
		`DB_PASSWORD="Sup3r-s3cret"`:                 RulePassword,
		`password: Hunter2Hunter2!`:                  RulePassword,
		`"apiKey": "9fK2xQ7mPz4L"`:                   RulePassword,
		// not secrets
		"ghp_short":                                       "",
		"AKIA1234":                                        "",
		`password = "changeme123!A"`:                      "",
		`password: ${DB_PASSWORD}`:                        "",
		`password = os.Getenv("DB_PASSWORD")`:             "",
		`password: settings.Database.Password`:            "",
		`password = "********"`:                           "",
		`secretName: my-secret-volume`:                    "",
		`password_hash = "Ab1!Ab1!Ab1!"`:                  "",
		`pwd = "short"`:                                   "",
		fake("-----BEGIN PGP ", "PRIVATE KEY BLOCK-----"): "private-key",
	} {
		got := strings.Join(matchLine("app/config.yml", line, true), ",")
		assert.Equal(t, want, got, line)
	}
	assert.Empty(t, matchLine("app/config_test.go", `password := "Sup3r-s3cret"`, true), "tests skip the password rule")
	assert.Equal(t, []string{"github-token"}, matchLine("app/config_test.go", fakeGitHub, true), "but not the key rules")
}

type testRepo struct {
	t   *testing.T
	dir string
}

func newTestRepo(t *testing.T) *testRepo {
	r := &testRepo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	return r
}

func (r *testRepo) git(args ...string) string {
	out, err := r.try(args...)
	require.NoError(r.t, err, out)
	return out
}

func (r *testRepo) try(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// commit writes the files and commits them with the message; it gives the commit.
func (r *testRepo) commit(msg string, files map[string]string) string {
	for name, content := range files {
		require.NoError(r.t, os.MkdirAll(filepath.Dir(filepath.Join(r.dir, name)), 0o755))
		require.NoError(r.t, os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0o600))
	}
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", msg)
	return r.git("rev-parse", "HEAD")
}

func (r *testRepo) facade() gitrepo.RepositoryFacade {
	return gitrepo.RepositoryUnmanaged(filepath.Join(r.dir, ".git"))
}

func TestScan(t *testing.T) {
	r := newTestRepo(t)
	c0 := r.commit("start", map[string]string{"README.md": "hello\n", "logo.png": "\x00\x01" + fakeGitHub})
	c1 := r.commit("config", map[string]string{"config/app.env": "NAME=x\nAWS_KEY=" + fakeAWS + "\n", "my \"odd\"\tfile.txt": "+++ b/" + fakeGitHub + "\n"})
	c2 := r.commit("add the key "+fakeGitHub+"\n\n+++ b/x", map[string]string{"README.md": "hello\nworld\n" + strings.Repeat("y", 5000) + " " + fakeGitHub + "\n"})
	c3 := r.commit("keys", map[string]string{"id_ed25519": "line one\n" + fakePrivate + "\n", "fixtures/users.yml": "password: Sup3r-s3cret\n"})
	repo, ctx := r.facade(), t.Context()

	res, err := Scan(ctx, repo, []string{c3}, nil, Options{})
	require.NoError(t, err)
	assert.ElementsMatch(t, []Finding{
		{Rule: "aws-access-key", Path: "config/app.env", Line: 2, Commit: c1},
		{Rule: "github-token", Path: "my \"odd\"\tfile.txt", Line: 1, Commit: c1}, // an added line that looks like a diff header
		{Rule: "github-token", Path: "", Line: 1, Commit: c2},                     // the commit message
		{Rule: "github-token", Path: "README.md", Line: 3, Commit: c2},            // a long line is read whole
		{Rule: "private-key", Path: "id_ed25519", Line: 2, Commit: c3},
	}, res.Findings, "the binary file isn't read, nor the fixture's password")
	assert.NotEmpty(t, c0)

	res, err = Scan(ctx, repo, []string{c3}, []string{c2}, Options{})
	require.NoError(t, err)
	assert.Equal(t, []Finding{{Rule: "private-key", Path: "id_ed25519", Line: 2, Commit: c3}}, res.Findings, "only the new commits")

	allowed := Finding{Rule: "private-key", Path: "id_ed25519", Line: 2, Commit: c3}
	res, err = Scan(ctx, repo, []string{c3}, []string{c2}, Options{Allowed: func(f Finding) bool { return f.Key() == allowed.Key() }})
	require.NoError(t, err)
	assert.Empty(t, res.Findings, "marked not a secret")

	res, err = Scan(ctx, repo, []string{c3}, nil, Options{MaxFindings: 1})
	require.NoError(t, err)
	assert.Len(t, res.Findings, 1)
	assert.Equal(t, 4, res.More)

	res, err = Scan(ctx, repo, []string{c2}, []string{c1}, Options{MaxFileBytes: 1000})
	require.NoError(t, err)
	assert.Equal(t, []Finding{{Rule: "github-token", Path: "", Line: 1, Commit: c2}}, res.Findings)
	assert.Equal(t, 1, res.Skipped, "a change over the size limit is counted, not read")

	_, err = Scan(ctx, repo, []string{c3}, nil, Options{MaxDuration: time.Nanosecond})
	assert.ErrorIs(t, err, ErrTimeLimit, "out of time fails, it doesn't pass")

	_, err = Scan(ctx, repo, []string{strings.Repeat("0", 39) + "1"}, nil, Options{})
	assert.Error(t, err, "a commit that isn't there fails")
}

func TestScanMerge(t *testing.T) {
	r := newTestRepo(t)
	base := r.commit("base", map[string]string{"app.cfg": "a\nb\nc\n"})
	r.git("switch", "-q", "-c", "side")
	r.commit("side", map[string]string{"app.cfg": "a\nside\nc\n"})
	r.git("switch", "-q", "main")
	r.commit("main", map[string]string{"app.cfg": "a\nmain\nc\n"})
	_, err := r.try("merge", "-q", "side")
	require.Error(t, err, "conflicts: resolved by hand below, with a key only the merge adds")
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, "app.cfg"), []byte("a\nkey="+fakeAWS+"\nc\n"), 0o600))
	r.git("add", "-A")
	r.git("commit", "-q", "-m", "merge side")
	merge := r.git("rev-parse", "HEAD")

	res, err := Scan(t.Context(), r.facade(), []string{merge}, []string{base}, Options{})
	require.NoError(t, err)
	assert.Equal(t, []Finding{{Rule: "aws-access-key", Path: "app.cfg", Line: 2, Commit: merge}}, res.Findings)
}

func TestReadPatchesGarbled(t *testing.T) {
	s := &scanner{opts: DefaultOptions, res: &Result{}, seen: map[string]bool{}}
	assert.ErrorIs(t, s.readPatches(strings.NewReader("\x00abc\n+++ b/x\n@@ -0,0 +1,2 @@\n+one\n")), errGarbled, "a hunk cut short")
	assert.ErrorIs(t, s.readPatches(strings.NewReader("\x00abc\n+++ b/x\n@@ -0,0 +1,x @@\n")), errGarbled, "a header that doesn't read")
	assert.ErrorIs(t, s.readPatches(strings.NewReader("\x00abc\n+++ b/x\n@@ -0,0 +1,2 @@\n+one\n\x00def\n")), errGarbled, "a commit inside a hunk")
	assert.ErrorIs(t, s.readPatches(strings.NewReader("\x00abc\n+++ b/x\n@@ -0,0 +1,1 @@\nxone\n")), errGarbled, "a line without a marker")
	assert.ErrorIs(t, s.readPatches(strings.NewReader("+++ b/x\n@@ -0,0 +1,1 @@\n+one\n")), errGarbled, "a hunk before any commit")
	assert.ErrorIs(t, s.readPatches(strings.NewReader("\x00abc\ndiff --git a/x b/x\n@@ -0,0 +1,1 @@\n+one\n")), errGarbled, "a hunk before its file")
}

// TestReadPatchesSizeLimit: once a file's added lines pass the limit, the rest of that file is skipped, short lines too.
func TestReadPatchesSizeLimit(t *testing.T) {
	s := &scanner{opts: Options{MaxFileBytes: 60, MaxFindings: 10}, res: &Result{}, seen: map[string]bool{}}
	patch := "\x00abc\n+++ b/x\n@@ -0,0 +1,2 @@\n+" + strings.Repeat("x", 100) + "\n+key: " + fakeAWS + "\n+++ b/y\n@@ -0,0 +1,1 @@\n+key: " + fakeAWS + "\n"
	require.NoError(t, s.readPatches(strings.NewReader(patch)))
	assert.Equal(t, 1, s.res.Skipped)
	assert.Equal(t, []Finding{{Rule: "aws-access-key", Path: "y", Line: 1, Commit: "abc"}}, s.res.Findings)
}

func TestHunkHeader(t *testing.T) {
	for h, want := range map[string][3]int{"@@ -0,0 +1,3 @@": {1, 3, 1}, "@@ -4 +5 @@ func x()": {5, 1, 1}, "@@ -2,1 +1,0 @@": {1, 0, 1}, "@@@ -1,1 -1,1 +2,1 @@@": {2, 1, 2}} {
		start, count, parents, ok := hunkHeader(h)
		assert.True(t, ok, h)
		assert.Equal(t, want, [3]int{start, count, parents}, h)
	}
	for _, h := range []string{"@ -1 +1 @", "@@ -1 +x @@", "@@ -1 -2 @@", "@@ -0,0 +1,-1 @@", "@@ -0,0 +-1,2 @@", "@@ +1,2 @@", "@@ -1,1 -1,1 +2,1 @@", "@@@ -1,1 +2,1 @@@", "@@ -1 +1", "@@ -1 +1,+2 @@", "@@ -0,0 +1,0 @@@", "@@ -1 +1 @@x"} {
		_, _, _, ok := hunkHeader(h)
		assert.False(t, ok, h)
	}
}
