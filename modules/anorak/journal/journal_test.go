// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package journal

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	git.RunGitTests(m)
}

var sig = &git.Signature{Name: "gunter", Email: "gunter@noreply.example.com", When: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}

func newRepo(t *testing.T) git.RepositoryFacade {
	repo := gitrepo.RepositoryUnmanaged(t.TempDir())
	require.NoError(t, git.InitRepository(t.Context(), repo, "sha1"))
	return repo
}

func events(task, from, to int64) []agent.Envelope {
	var out []agent.Envelope
	for seq := from; seq <= to; seq++ {
		out = append(out, agent.Envelope{
			V: 1, ID: fmt.Sprintf("0193a8f2-6c1e-7%03x-9f10-%012x", task, seq), Task: task, Seq: seq, Time: sig.When,
			Kind: agent.KindComment, Actor: agent.Actor{Type: agent.ActorUser, UserID: 2},
		})
	}
	return out
}

func meta(index int64) Meta {
	return Meta{Index: index, Title: "Add dark mode", BaseBranch: "main", Phase: agent.PhasePlan, Status: agent.StatusQueued, DriverID: 2}
}

func TestAppendAndRead(t *testing.T) {
	ctx, repo := t.Context(), newRepo(t)
	first, err := Append(ctx, repo, git.Sha1ObjectFormat, "", events(1, 1, 2), meta(1), sig)
	require.NoError(t, err)
	head, err := Head(ctx, repo, 1)
	require.NoError(t, err)
	assert.Equal(t, first, head)

	second, err := Append(ctx, repo, git.Sha1ObjectFormat, first, events(1, 3, 3), meta(1), sig)
	require.NoError(t, err)

	commits, err := Read(ctx, repo, 1, "", 0)
	require.NoError(t, err)
	require.Len(t, commits, 2)
	assert.Equal(t, []string{first, second}, []string{commits[0].ID, commits[1].ID})
	assert.Len(t, commits[0].Events, 2)
	assert.EqualValues(t, 3, commits[1].Meta.HeadSeq)
	assert.Equal(t, SchemaVersion, commits[1].Meta.Schema)

	since, err := Read(ctx, repo, 1, first, 2)
	require.NoError(t, err)
	require.Len(t, since, 1)
	assert.Equal(t, second, since[0].ID)

	stdout, _, err := gitcmd.NewCommand("ls-tree", "-r", "--name-only").AddDynamicArguments(second).WithRepo(repo).RunStdString(ctx)
	require.NoError(t, err)
	assert.Equal(t, "events/000000/000000000001.jsonl\nevents/000000/000000000003.jsonl\ntask.json\n", stdout)
	message, _, err := gitcmd.NewCommand("log", "-1", "--format=%an <%ae>%n%B").AddDynamicArguments(second).WithRepo(repo).RunStdString(ctx)
	require.NoError(t, err)
	assert.Equal(t, "gunter <gunter@noreply.example.com>\ncomment 3-3\n\nAnorak-Schema: 1\n\n", message)

	_, err = Append(ctx, repo, git.Sha1ObjectFormat, "", events(2, 1, 1), meta(2), sig)
	require.NoError(t, err)
	indexes, err := List(ctx, repo)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int64{1, 2}, indexes)
}

func TestAppendCompareAndSwap(t *testing.T) {
	ctx, repo := t.Context(), newRepo(t)
	first, err := Append(ctx, repo, git.Sha1ObjectFormat, "", events(1, 1, 1), meta(1), sig)
	require.NoError(t, err)
	_, err = Append(ctx, repo, git.Sha1ObjectFormat, "", events(1, 1, 1), meta(1), sig)
	assert.ErrorIs(t, err, ErrConflict, "creating a task that exists")
	_, err = Append(ctx, repo, git.Sha1ObjectFormat, first, events(1, 2, 2), meta(1), sig)
	require.NoError(t, err)
	_, err = Append(ctx, repo, git.Sha1ObjectFormat, first, events(1, 2, 2), meta(1), sig)
	assert.ErrorIs(t, err, ErrConflict, "appending on a stale head")
}

func TestAppendRefusesBadBatches(t *testing.T) {
	ctx, repo := t.Context(), newRepo(t)
	gap := append(events(1, 1, 1), events(1, 3, 3)...)
	for name, batch := range map[string][]agent.Envelope{
		"empty":        nil,
		"a gap":        gap,
		"too many":     events(1, 1, MaxBatchEvents+1),
		"another task": events(2, 1, 1),
	} {
		_, err := Append(ctx, repo, git.Sha1ObjectFormat, "", batch, meta(1), sig)
		assert.Error(t, err, name)
	}
	big := events(1, 1, 5)
	for i := range big {
		big[i].Data = []byte(`"` + strings.Repeat("a", MaxBatchBytes/4) + `"`)
	}
	_, err := Append(ctx, repo, git.Sha1ObjectFormat, "", big, meta(1), sig)
	assert.Error(t, err, "over the byte limit")
	_, err = Append(ctx, repo, git.Sha1ObjectFormat, "", events(1, 2, 2), meta(1), sig)
	assert.ErrorIs(t, err, ErrDamaged, "a journal starts at seq 1")
	head, err := Head(ctx, repo, 1)
	require.NoError(t, err)
	assert.Empty(t, head, "nothing was written")

	first, err := Append(ctx, repo, git.Sha1ObjectFormat, "", events(1, 1, 1), meta(1), sig)
	require.NoError(t, err)
	_, err = Append(ctx, repo, git.Sha1ObjectFormat, first, events(1, 3, 3), meta(1), sig)
	assert.ErrorIs(t, err, ErrDamaged, "a batch continues its parent")
	head, err = Head(ctx, repo, 1)
	require.NoError(t, err)
	assert.Equal(t, first, head)
}

func TestReadNoticesLostHistory(t *testing.T) {
	ctx, repo := t.Context(), newRepo(t)
	first, err := Append(ctx, repo, git.Sha1ObjectFormat, "", events(1, 1, 1), meta(1), sig)
	require.NoError(t, err)
	second, err := Append(ctx, repo, git.Sha1ObjectFormat, first, events(1, 2, 2), meta(1), sig)
	require.NoError(t, err)
	setRef := func(target string) {
		require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments(agent.TaskRef(1), target).WithRepo(repo).Run(ctx))
	}

	setRef(first)
	_, err = Read(ctx, repo, 1, second, 2)
	assert.ErrorIs(t, err, ErrDamaged, "a rolled-back journal")

	require.NoError(t, gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(agent.TaskRef(1)).WithRepo(repo).Run(ctx))
	_, err = Read(ctx, repo, 1, second, 2)
	assert.ErrorIs(t, err, ErrDamaged, "a deleted journal")

	blob, err := hashObject(ctx, repo, []byte("not a commit"))
	require.NoError(t, err)
	setRef(blob)
	_, err = Head(ctx, repo, 1)
	assert.ErrorIs(t, err, ErrDamaged, "a ref at a blob")
	_, err = Read(ctx, repo, 1, "", 0)
	assert.ErrorIs(t, err, ErrDamaged)
}

func TestSHA256(t *testing.T) {
	if !slices.Contains(git.DefaultFeatures().SupportedObjectFormats, git.Sha256ObjectFormat) {
		t.Skip("git without sha256")
	}
	ctx := t.Context()
	repo := gitrepo.RepositoryUnmanaged(t.TempDir())
	require.NoError(t, git.InitRepository(ctx, repo, "sha256"))
	first, err := Append(ctx, repo, git.Sha256ObjectFormat, "", events(1, 1, 1), meta(1), sig)
	require.NoError(t, err)
	assert.Len(t, first, 64)
	_, err = Append(ctx, repo, git.Sha256ObjectFormat, first, events(1, 2, 2), meta(1), sig)
	require.NoError(t, err)
	commits, err := Read(ctx, repo, 1, "", 0)
	require.NoError(t, err)
	assert.Len(t, commits, 2)
}

// forge writes a commit on the task's ref the way a broken or malicious writer might, through a scratch index.
func forge(t *testing.T, repo git.RepositoryFacade, parent string, edit func(index func(args ...string))) {
	ctx := t.Context()
	env := append(os.Environ(), "GIT_INDEX_FILE="+t.TempDir()+"/index")
	run := func(args ...string) string {
		stdout, _, err := gitcmd.NewCommand().AddArguments(gitcmd.ToTrustedCmdArgs(args)...).WithEnv(env).WithRepo(repo).RunStdString(ctx)
		require.NoError(t, err, args)
		return strings.TrimSpace(stdout)
	}
	run("read-tree", parent)
	edit(func(args ...string) { run(args...) })
	tree := run("write-tree")
	commit := run("commit-tree", tree, "-p", parent, "-m", "forged")
	run("update-ref", agent.TaskRef(1), commit)
}

func TestReadFindsDamage(t *testing.T) {
	blob := func(t *testing.T, repo git.RepositoryFacade, content string) string {
		id, err := hashObject(t.Context(), repo, []byte(content))
		require.NoError(t, err)
		return id
	}
	for name, edit := range map[string]func(t *testing.T, repo git.RepositoryFacade, index func(...string)){
		"an old events file changed": func(t *testing.T, repo git.RepositoryFacade, index func(...string)) {
			index("update-index", "--cacheinfo", "100644,"+blob(t, repo, "{}\n")+",events/000000/000000000001.jsonl")
		},
		"an old events file deleted": func(t *testing.T, repo git.RepositoryFacade, index func(...string)) {
			index("read-tree", "--empty")
			index("update-index", "--add", "--cacheinfo", "100644,"+blob(t, repo, `{"schema":1,"index":1,"head_seq":1}`)+",task.json")
		},
		"an extra file": func(t *testing.T, repo git.RepositoryFacade, index func(...string)) {
			index("update-index", "--add", "--cacheinfo", "100644,"+blob(t, repo, "x")+",notes.txt")
		},
		"a file at the wrong path": func(t *testing.T, repo git.RepositoryFacade, index func(...string)) {
			index("update-index", "--add", "--cacheinfo", "100644,"+blob(t, repo, "x")+",events/000000/000000000009.jsonl")
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, repo := t.Context(), newRepo(t)
			first, err := Append(ctx, repo, git.Sha1ObjectFormat, "", events(1, 1, 1), meta(1), sig)
			require.NoError(t, err)
			forge(t, repo, first, func(index func(...string)) { edit(t, repo, index) })
			commits, err := Read(ctx, repo, 1, "", 0)
			assert.ErrorIs(t, err, ErrDamaged)
			require.Len(t, commits, 1, "the valid prefix is kept")
			assert.Equal(t, first, commits[0].ID)
		})
	}

	t.Run("an unknown kind", func(t *testing.T) {
		ctx, repo := t.Context(), newRepo(t)
		first, err := Append(ctx, repo, git.Sha1ObjectFormat, "", events(1, 1, 1), meta(1), sig)
		require.NoError(t, err)
		line := `{"v":1,"id":"0193a8f2-6c1e-7001-9f10-000000000002","task":1,"seq":2,"time":"2026-11-14T12:00:00Z","kind":"task.unheard_of","actor":{"type":"system"}}`
		forge(t, repo, first, func(index func(...string)) {
			index("update-index", "--add", "--cacheinfo", "100644,"+blob(t, repo, line+"\n")+",events/000000/000000000002.jsonl")
			index("update-index", "--cacheinfo", "100644,"+blob(t, repo, `{"schema":1,"index":1,"head_seq":2}`)+",task.json")
		})
		commits, err := Read(ctx, repo, 1, "", 0)
		assert.ErrorIs(t, err, ErrDamaged)
		assert.Len(t, commits, 1)
	})
}
