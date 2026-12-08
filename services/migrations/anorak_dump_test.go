// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package migrations

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// codeRepoWithConversation is a bare code repo with a branch and, as one whose conversations weren't moved yet has
// it, a journal under refs/anorak/tasks/1; it returns the repo and the two commits.
func codeRepoWithConversation(t *testing.T) (repo gitrepo.RepositoryFacade, code, conversation string) {
	ctx := t.Context()
	repo = gitrepo.RepositoryUnmanaged(filepath.Join(t.TempDir(), "repo.git"))
	require.NoError(t, git.InitRepository(ctx, repo, "sha1"))
	code = gitIn(t, repo, "commit-tree", gitIn(t, repo, "mktree"), "-m", "code")
	gitIn(t, repo, "update-ref", "refs/heads/main", code)
	gitIn(t, repo, "symbolic-ref", "HEAD", "refs/heads/main")
	when := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	conversation, err := journal.Append(ctx, repo, git.ObjectFormatFromName("sha1"), "", []agent.Envelope{{
		V: 1, ID: "0193a8f2-6c1e-7001-9f10-000000000001", Task: 1, Seq: 1, Time: when, Kind: agent.KindComment,
		Actor: agent.Actor{Type: agent.ActorUser, UserID: 2},
	}}, journal.Meta{Index: 1, Title: "t", BaseBranch: "main", Phase: agent.PhasePlan, Status: agent.StatusQueued, DriverID: 2},
		&git.Signature{Name: "gunter", Email: "gunter@noreply.example.com", When: when})
	require.NoError(t, err)
	return repo, code, conversation
}

func gitIn(t *testing.T, repo gitrepo.RepositoryFacade, args ...string) string {
	out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithRepo(repo).
		WithEnv([]string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}).RunStdString(t.Context())
	require.NoError(t, err)
	return strings.TrimSpace(out)
}

func hasObject(t *testing.T, repo gitrepo.RepositoryFacade, object string) bool {
	_, _, err := gitcmd.NewCommand("cat-file", "-e").AddDynamicArguments(object).WithRepo(repo).RunStdString(t.Context())
	return err == nil
}

func TestDropAgentConversations(t *testing.T) {
	ctx := t.Context()
	repo, code, conversation := codeRepoWithConversation(t)
	// what a gc would keep: one big pack, marked to be kept, under a threshold that keeps big packs
	gitIn(t, repo, "repack", "-a", "-d")
	gitIn(t, repo, "config", "gc.bigPackThreshold", "1")
	packs, err := filepath.Glob(filepath.Join(gitrepo.RepoLocalPath(repo), "objects", "pack", "*.pack"))
	require.NoError(t, err)
	require.Len(t, packs, 1)
	require.NoError(t, os.WriteFile(strings.TrimSuffix(packs[0], ".pack")+".keep", nil, 0o644))

	dir := gitrepo.RepoLocalPath(repo)
	require.NoError(t, dropAgentConversations(ctx, dir, time.Minute))
	assert.Equal(t, "refs/heads/main", gitIn(t, repo, "for-each-ref", "--format=%(refname)"))
	assert.Equal(t, "refs/heads/main", gitIn(t, repo, "symbolic-ref", "HEAD"))
	assert.False(t, hasObject(t, repo, conversation), "the conversation's objects are gone")
	assert.True(t, hasObject(t, repo, code))
	assert.Equal(t, "1", gitIn(t, repo, "config", "gc.bigPackThreshold"), "the clone's config is kept")
	entries, err := os.ReadDir(filepath.Dir(dir))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary repo is left")

	require.NoError(t, dropAgentConversations(ctx, dir, time.Minute), "a repo without conversations")
}

func TestDropAgentConversationsKeepsADetachedHead(t *testing.T) {
	ctx := t.Context()
	repo, code, conversation := codeRepoWithConversation(t)
	detached := gitIn(t, repo, "commit-tree", gitIn(t, repo, "mktree"), "-p", code, "-m", "only HEAD reaches it")
	gitIn(t, repo, "update-ref", "--no-deref", "HEAD", detached)

	require.NoError(t, dropAgentConversations(ctx, gitrepo.RepoLocalPath(repo), time.Minute))
	assert.Equal(t, detached, gitIn(t, repo, "rev-parse", "HEAD"))
	_, _, err := gitcmd.NewCommand("symbolic-ref", "-q", "HEAD").WithRepo(repo).RunStdString(ctx)
	assert.True(t, gitcmd.IsErrorExitCode(err, 1), "HEAD stays detached")
	assert.True(t, hasObject(t, repo, detached))
	assert.False(t, hasObject(t, repo, conversation))
}

func TestExportCloneLeavesUnreachableConversations(t *testing.T) {
	ctx := t.Context()
	source, code, conversation := codeRepoWithConversation(t)
	gitIn(t, source, "update-ref", "-d", "refs/anorak/tasks/1") // as a migration leaves the code repo: ref gone, objects not yet
	require.True(t, hasObject(t, source, conversation))

	dir := filepath.Join(t.TempDir(), "git")
	require.NoError(t, git.Clone(ctx, gitrepo.RepoLocalPath(source), dir, git.CloneRepoOptions{Mirror: true, NoLocal: true, Quiet: true}))
	clone := gitrepo.RepositoryUnmanaged(dir)
	require.NoError(t, dropAgentConversations(ctx, dir, time.Minute))
	assert.False(t, hasObject(t, clone, conversation))
	assert.True(t, hasObject(t, clone, code))
}
