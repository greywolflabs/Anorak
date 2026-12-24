// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shCmd is the command sh runs, for a test that gives it standard input.
func shCmd(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	return cmd
}

// entry is the inventory entry the test names.
func entry(t *testing.T, u *UnixUser, match func(runner.InventoryEntry) bool) runner.InventoryEntry {
	t.Helper()
	entries, err := u.Inventory()
	require.NoError(t, err)
	for _, e := range entries {
		if match(e) {
			return e
		}
	}
	require.FailNow(t, "no such inventory entry")
	return runner.InventoryEntry{}
}

// checkBundle checks a bundle against its manifest as the server does, and fetches it into a new repository there.
func checkBundle(t *testing.T, bundle []byte, m *agent.SaveManifest) string {
	t.Helper()
	require.NoError(t, m.Validate(m.Kind))
	refs, format, n, err := agent.ReadBundleHeader(bytes.NewReader(bundle))
	require.NoError(t, err)
	assert.True(t, agent.SameRefs(refs, m.Refs), "the bundle holds exactly the manifest's refs")
	require.NoError(t, agent.CheckPackSizes(t.Context(), bytes.NewReader(bundle[n:]), map[string]int{"sha1": 20, "sha256": 32}[format], 64*1024*1024),
		"offset deltas only, as the server takes")
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "b"), bundle, 0o600))
	sh(t, dir, "git", "init", "--quiet", "--bare", "r.git")
	sh(t, dir, "git", "--git-dir=r.git", "fetch", "--quiet", "--no-tags", filepath.Join(dir, "b"), "+refs/*:refs/*")
	return filepath.Join(dir, "r.git")
}

// TestExportWorkspace exports a folder's unsaved work as save keeps it, without touching the folder, and nothing for
// a clean one.
func TestExportWorkspace(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	build := func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild }
	var out bytes.Buffer
	res, err := u.Export(t.Context(), entry(t, u, build), "saved", &out)
	require.NoError(t, err)
	assert.True(t, res.Empty, "a clean folder has nothing to save")
	assert.Zero(t, out.Len())

	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "local.txt"), []byte("local"), 0o644))
	sh(t, ws.Dir(), "git", "add", "local.txt")
	sh(t, ws.Dir(), "git", "commit", "--quiet", "-m", "local")
	local := sh(t, ws.Dir(), "git", "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "README.md"), []byte("staged\n"), 0o644))
	sh(t, ws.Dir(), "git", "add", "README.md")
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "README.md"), []byte("on disk\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "new.txt"), []byte("new"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".gitignore"), []byte(".env\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".env"), []byte("SECRET=1"), 0o644))
	res, err = u.Export(t.Context(), entry(t, u, build), "saved by the test", &out)
	require.NoError(t, err)
	require.NotNil(t, res.Manifest)
	m := res.Manifest
	assert.Equal(t, local, m.Head)
	assert.Equal(t, "task/1-x", m.Branch)
	assert.Equal(t, []int64{1}, m.Tasks)
	repo := checkBundle(t, out.Bytes(), m)
	git := func(args ...string) string {
		return sh(t, repo, append([]string{"git", "--git-dir=" + repo}, args...)...)
	}
	snap := m.Snapshot.Commit
	assert.Equal(t, local, git("rev-parse", snap+"^1"), "with the commit only this host had, and all its history")
	assert.Equal(t, base, git("rev-parse", snap+"^1^"))
	assert.Equal(t, "on disk", git("show", snap+":README.md"))
	assert.Equal(t, "staged", git("show", snap+"^2:README.md"))
	assert.Equal(t, "new", git("show", snap+"^3:new.txt"))
	assert.NotContains(t, git("ls-tree", "-r", "--name-only", snap), ".env", "ignored files stay out")
	assert.Contains(t, git("log", "-1", "--format=%B", snap), "saved by the test")

	mirror := c.layout(c.Users["2"]).mirror(7)
	assert.Empty(t, sh(t, mirror, "git", "--git-dir="+mirror, "for-each-ref", exportRef), "the export's ref is gone")
	assert.Equal(t, "README.md", sh(t, ws.Dir(), "git", "diff", "--cached", "--name-only"), "the folder's index is as it was")
	assert.FileExists(t, filepath.Join(ws.Dir(), ".env"))
}

// TestExportMirror exports a mirror's saved refs, local branches and stash entries under their names, never the
// refs that came from the server.
func TestExportMirror(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	sh(t, ws.Dir(), "git", "checkout", "--quiet", "-b", "local")
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "a.txt"), []byte("a"), 0o644))
	sh(t, ws.Dir(), "git", "add", "a.txt")
	sh(t, ws.Dir(), "git", "commit", "--quiet", "-m", "a")
	for _, content := range []string{"first", "second"} {
		require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "README.md"), []byte(content), 0o644))
		sh(t, ws.Dir(), "git", "stash", "--quiet")
	}
	text := strings.Repeat("a line that stays the same in every version\n", 2000)
	for i := range 4 { // versions git stores as deltas
		require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "big.txt"), []byte(text+strconv.Itoa(i)), 0o644))
		sh(t, ws.Dir(), "git", "add", "big.txt")
		sh(t, ws.Dir(), "git", "commit", "--quiet", "-m", "big")
	}
	mirror := c.layout(c.Users["2"]).mirror(7)
	git := func(args ...string) string {
		return sh(t, mirror, append([]string{"git", "--git-dir=" + mirror}, args...)...)
	}
	// packed with bitmaps and deltas naming their bases by ID, which git bundle would otherwise copy
	git("-c", "repack.useDeltaBaseOffset=false", "repack", "-adbq")
	git("update-ref", "refs/anorak/saved/task-1/1", base)
	git("update-ref", "refs/anorak/saved/server/9/x", base)
	git("update-ref", exportRef+"99", base) // left by an export interrupted harder than its cleanup
	git("update-ref", stashRef+"7", base)

	var out bytes.Buffer
	res, err := u.Export(t.Context(), entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror }), "", &out)
	require.NoError(t, err)
	require.NotNil(t, res.Manifest)
	var names []string
	for _, r := range res.Manifest.Refs {
		names = append(names, r.Name)
	}
	assert.ElementsMatch(t, []string{"refs/anorak/saved/task-1/1", "refs/heads/local", "refs/heads/task/1-x", "refs/anorak/stash/0", "refs/anorak/stash/1"}, names)
	assert.Equal(t, []string{"refs/anorak/stash/1", "refs/anorak/stash/0"}, names[len(names)-2:], "stash entries oldest first, named by stash@{n}")
	repo := checkBundle(t, out.Bytes(), res.Manifest)
	assert.Equal(t, "second", sh(t, repo, "git", "--git-dir="+repo, "show", "refs/anorak/stash/0:README.md"), "the newest stash entry is 0")
	assert.Equal(t, "first", sh(t, repo, "git", "--git-dir="+repo, "show", "refs/anorak/stash/1:README.md"))
	assert.Empty(t, git("for-each-ref", stashRef), "the stash entries' refs are gone after")
	assert.Empty(t, git("for-each-ref", exportRef), "and an interrupted export's")
	assert.Equal(t, []int64{1}, res.Manifest.Tasks)
}

// TestExportTooMany reports a mirror holding more refs than a save can, and writes no bundle.
func TestExportTooMany(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	mirror := c.layout(c.Users["2"]).mirror(7)
	var stdin strings.Builder
	for i := range agent.MaxSaveRefs + 1 {
		fmt.Fprintf(&stdin, "create refs/heads/many/%d %s\n", i, base)
	}
	cmd := shCmd(mirror, "git", "--git-dir="+mirror, "update-ref", "--stdin")
	cmd.Stdin = strings.NewReader(stdin.String())
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	var bundle bytes.Buffer
	res, err := u.Export(t.Context(), entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror }), "", &bundle)
	require.NoError(t, err)
	assert.Contains(t, res.TooMany, "more than the 4096")
	assert.Nil(t, res.Manifest)
	assert.Zero(t, bundle.Len())
}

// TestRemove deletes exactly the workspace, quarantined folder or mirror named, and its record, and refuses a
// quarantine name that would reach elsewhere.
func TestRemove(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	l := c.layout(c.Users["2"])
	damaged := filepath.Join(l.root, "worktrees", ".damaged", "7-9-4")
	require.NoError(t, os.MkdirAll(damaged, 0o700))
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: buildKey(t, agent.WorkspaceBuild, 9), Gen: 4, Path: damaged}))

	bad := entry(t, u, func(e runner.InventoryEntry) bool { return e.Quarantine != "" })
	bad.Quarantine = "7-x/../../../mirrors/7.git" // the mirror, if the name weren't checked
	require.Error(t, u.Remove(t.Context(), bad), "the runner finds no such quarantine")
	_, err := run(u.historical(t.Context(), bad.OSUser, bad.OSUID, "remove"), []byte(`{"repo":7,"quarantine":"7-x/../../../mirrors/7.git"}`))
	require.ErrorContains(t, err, "no quarantined folder", "and nor does the launcher")
	assert.DirExists(t, l.mirror(7))

	require.NoError(t, u.Remove(t.Context(), entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })))
	assert.NoDirExists(t, ws.Dir())
	require.NoError(t, u.Remove(t.Context(), entry(t, u, func(e runner.InventoryEntry) bool { return e.Quarantine != "" })))
	assert.NoDirExists(t, damaged)
	require.NoError(t, u.Remove(t.Context(), entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })))
	assert.NoDirExists(t, l.mirror(7))
	entries, err := u.Inventory()
	require.NoError(t, err)
	assert.Empty(t, entries, "each record goes with what it named")
}

// TestHistoricalMode runs export and remove as the OS user and UID a record names, refuses another UID, prepare and
// exec, and a mirror reached through a symlink.
func TestHistoricalMode(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	me, err := user.Current()
	require.NoError(t, err)
	uid, err := strconv.Atoi(me.Uid)
	require.NoError(t, err)
	req := []byte(`{"repo":7,"kind":"mirror","gen":1}`)
	_, err = run(u.historical(t.Context(), me.Username, uid+1, "export"), req)
	assert.ErrorContains(t, err, "not "+strconv.Itoa(uid+1), "a reused name with another account behind it")
	_, err = run(u.historical(t.Context(), me.Username, uid, "prepare"), req)
	assert.ErrorContains(t, err, "only for probe, settle, export, remove, added, inventory, terminal-close, processes, app-forget and app-output")

	mirror := c.layout(c.Users["2"]).mirror(7)
	require.NoError(t, os.Rename(mirror, mirror+".real"))
	require.NoError(t, os.Symlink(mirror+".real", mirror))
	var out bytes.Buffer
	_, err = u.Export(t.Context(), entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror }), "", &out)
	assert.ErrorContains(t, err, "is not a directory of the sandbox", "a symlinked mirror is refused")
}

// TestExportFailures covers what can go wrong around an export: a writer that fails stops the launcher and is
// answered; a quarantine an earlier export made is found again; a task history longer than a save names and a
// frame naming other tasks are refused; and exports of one mirror run one at a time.
func TestExportFailures(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "new.txt"), []byte("new"), 0o644))
	build := func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild }

	full := errors.New("the spool is full")
	_, err := u.Export(t.Context(), entry(t, u, build), "", writerFunc(func([]byte) (int, error) { return 0, full }))
	require.ErrorIs(t, err, full, "the writer's error is answered")

	held := u.lockOf(exportLock{OSUser: c.Users["2"], Repo: 7})
	done := make(chan error, 1)
	go func() {
		var out bytes.Buffer
		_, err := u.Export(t.Context(), entry(t, u, build), "", &out)
		done <- err
	}()
	select {
	case <-done:
		require.FailNow(t, "an export ran while another export of the mirror held it")
	case <-time.After(300 * time.Millisecond):
	}
	held()
	require.NoError(t, <-done)

	mirror := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })
	m, _, err := u.records.loadMirror(MirrorKey{Person: mirror.Person, OSUser: mirror.OSUser, UID: mirror.OSUID, Repo: 7})
	require.NoError(t, err)
	for task := int64(2); len(m.Tasks) <= agent.MaxSaveTasks; task++ {
		m.Tasks = append(m.Tasks, task)
	}
	require.NoError(t, u.records.saveMirror(m))
	var out bytes.Buffer
	res, err := u.Export(t.Context(), mirror, "", &out)
	require.NoError(t, err)
	assert.Contains(t, res.TooMany, "tasks", "a history longer than a save names is reported, not cut")
	assert.Zero(t, out.Len())

	// a folder that fails validation is quarantined; asked again after a crash, export finds the quarantine
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
	e := entry(t, u, build)
	req := []byte(fmt.Sprintf(`{"repo":7,"kind":"build","task":1,"gen":%d}`, e.Gen))
	for range 2 {
		out, err := run(u.historical(t.Context(), e.OSUser, e.OSUID, "export"), req)
		require.NoError(t, err)
		assert.Contains(t, string(out), `"quarantined"`)
	}
}

// TestHistoricalOwnership checks that an operation for the account a record names reads no folder or git metadata
// that isn't that account's own, and accepts an absence only beneath its own directories.
func TestHistoricalOwnership(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	l := c.layout(c.Users["2"])
	me, err := user.Current()
	require.NoError(t, err)
	uid, err := strconv.Atoi(me.Uid)
	require.NoError(t, err)
	other := uid + 1
	f := &folder{l: l, ctx: t.Context(), env: l.exportEnv(c, me.Username), mirror: l.mirror(7), dir: ws.Dir(), owner: &other, req: &PrepareRequest{Repo: 7, Task: 1, Kind: agent.WorkspaceBuild}}
	_, err = f.validate()
	assert.ErrorContains(t, err, "must belong to uid "+strconv.Itoa(other))
	head := sh(t, l.mirror(7), "git", "--git-dir="+l.mirror(7), "worktree", "list", "--porcelain")
	admin := filepath.Join(l.mirror(7), "worktrees", "1")
	adminHead, err := os.ReadFile(filepath.Join(admin, "HEAD"))
	require.NoError(t, err)
	_, err = f.quarantine(1)
	require.ErrorIs(t, err, errNotOwned, "nor is it quarantined, touching someone else's metadata")
	assert.DirExists(t, ws.Dir())
	assert.Equal(t, head, sh(t, l.mirror(7), "git", "--git-dir="+l.mirror(7), "worktree", "list", "--porcelain"))
	again, err := os.ReadFile(filepath.Join(admin, "HEAD"))
	require.NoError(t, err)
	assert.Equal(t, adminHead, again)
	assert.NoFileExists(t, filepath.Join(admin, "locked"))

	// settle reads and writes nothing of a mirror that isn't the account's own
	config := filepath.Join(l.mirror(7), "config")
	require.NoError(t, os.WriteFile(config, []byte("[core]\n\tbare = true\n# marker\n"), 0o600))
	resp, err := l.settle(t.Context(), c, me.Username, &other, &SettleRequest{
		Repo: 7, Kind: agent.WorkspaceBuild, Task: 1,
		Record: &Record{State: StateChanging, Start: &Position{Commit: base}, Target: &Position{Commit: base}},
	})
	require.NoError(t, err)
	assert.False(t, resp.Finished)
	b, err := os.ReadFile(config)
	require.NoError(t, err)
	assert.Contains(t, string(b), "# marker", "the mirror's config is left as it is")
	var out bytes.Buffer
	require.ErrorIs(t, l.export(t.Context(), c, me.Username, other, &ExportRequest{Repo: 7, Kind: agent.WorkspaceBuild, Task: 1, Gen: 1}, &out), errNotOwned)
	assert.DirExists(t, ws.Dir(), "export quarantines nothing that isn't the account's own")
	f.owner = &uid
	_, err = f.validate()
	require.NoError(t, err)

	// an absent workspace behind a symlinked directory isn't taken as removed
	elsewhere := t.TempDir()
	repoDir := filepath.Join(l.root, "worktrees", "7")
	require.NoError(t, os.Rename(repoDir, repoDir+".real"))
	require.NoError(t, os.Symlink(elsewhere, repoDir))
	_, err = run(u.historical(t.Context(), me.Username, uid, "remove"), []byte(`{"repo":7,"kind":"build","task":2}`))
	require.Error(t, err)
}

// TestRemoveQuarantineIdentity refuses to remove a quarantined folder for an entry whose identity or generation
// isn't the one its record names, and keeps the record.
func TestRemoveQuarantineIdentity(t *testing.T) {
	u, c := testSandbox(t, nil)
	l := c.layout(c.Users["2"])
	damaged := filepath.Join(l.root, "worktrees", ".damaged", "7-9-4")
	require.NoError(t, os.MkdirAll(damaged, 0o700))
	key := buildKey(t, agent.WorkspaceBuild, 9)
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: key, Gen: 4, Path: damaged}))
	e := entry(t, u, func(e runner.InventoryEntry) bool { return e.Quarantine != "" })
	for _, wrong := range []func(*runner.InventoryEntry){
		func(e *runner.InventoryEntry) { e.Person = 4 },
		func(e *runner.InventoryEntry) { e.Gen = 5 },
		func(e *runner.InventoryEntry) { e.Task = 8 },
	} {
		w := e
		wrong(&w)
		require.Error(t, u.Remove(t.Context(), w))
	}
	assert.DirExists(t, damaged)
	_, _, err := u.records.loadDamaged("7-9-4")
	require.NoError(t, err, "its record stays")
	require.NoError(t, u.Remove(t.Context(), e))
	assert.NoDirExists(t, damaged)
}

// TestExportBrokenRefs refuses to export a mirror with a ref git can't read, a branch or the stash, rather than leave
// it out of the save; and takes a task history of large task numbers.
func TestExportBrokenRefs(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	mirror := c.layout(c.Users["2"]).mirror(7)
	mirrorEntry := func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror }
	for _, ref := range []string{"refs/heads/bad", "refs/stash"} {
		path := filepath.Join(mirror, ref)
		require.NoError(t, os.WriteFile(path, []byte("garbage\n"), 0o600))
		var out bytes.Buffer
		_, err := u.Export(t.Context(), entry(t, u, mirrorEntry), "", &out)
		require.ErrorContains(t, err, "can't read", ref)
		require.NoError(t, os.Remove(path))
	}

	// a stash whose reflog expired keeps its newest entry, which is the ref itself
	ws := c.layout(c.Users["2"]).workspace(7, agent.WorkspaceBuild, 1)
	require.NoError(t, os.WriteFile(filepath.Join(ws, "README.md"), []byte("stashed long ago"), 0o644))
	sh(t, ws, "git", "stash", "--quiet")
	sh(t, mirror, "git", "--git-dir="+mirror, "reflog", "expire", "--expire=now", "refs/stash")
	var stashed bytes.Buffer
	res, err := u.Export(t.Context(), entry(t, u, mirrorEntry), "", &stashed)
	require.NoError(t, err)
	require.NotNil(t, res.Manifest)
	repo := checkBundle(t, stashed.Bytes(), res.Manifest)
	assert.Equal(t, "stashed long ago", sh(t, repo, "git", "--git-dir="+repo, "show", "refs/anorak/stash/0:README.md"))

	e := entry(t, u, mirrorEntry)
	m, _, err := u.records.loadMirror(MirrorKey{Person: e.Person, OSUser: e.OSUser, UID: e.OSUID, Repo: 7})
	require.NoError(t, err)
	m.Tasks = nil
	for i := range int64(agent.MaxSaveTasks) {
		m.Tasks = append(m.Tasks, 1_000_000_000_000_000_000+i) // as long as task numbers get
	}
	require.NoError(t, u.records.saveMirror(m))
	var out bytes.Buffer
	res, err = u.Export(t.Context(), e, "", &out)
	require.NoError(t, err)
	require.NotNil(t, res.Manifest)
	assert.Len(t, res.Manifest.Tasks, agent.MaxSaveTasks)
}
