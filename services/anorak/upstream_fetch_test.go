// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFetchRepoUpstream: an imported repo fetches its upstream's branches into refs/upstream/heads/, pruning only
// there, and a task's first build turn starts from upstream's base branch when the repo's own is behind it.
func TestFetchRepoUpstream(t *testing.T) {
	f := newAgentsFixture(t)
	repo := f.repo
	setOriginal := func(service api.GitServiceType, url string) {
		repo.OriginalServiceType, repo.OriginalURL = service, url
		_, err := db.GetEngine(f.ctx).ID(repo.ID).Cols("original_service_type", "original_url").Update(repo)
		require.NoError(t, err)
	}
	service, url := repo.OriginalServiceType, repo.OriginalURL
	setOriginal(api.GithubService, "https://github.com/acme/app")
	defer setOriginal(service, url)
	dir := t.TempDir()
	upstream := filepath.Join(dir, "acme", "app.git")
	git := func(gitDir string, args ...string) string {
		t.Helper()
		out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithDir(gitDir).RunStdString(f.ctx)
		require.NoError(t, err, args)
		return strings.TrimSpace(out)
	}
	_, _, cloneErr := gitcmd.NewCommand("clone", "--bare", "--quiet").AddDynamicArguments(gitrepo.RepoLocalPath(repo), upstream).RunStdString(f.ctx)
	require.NoError(t, cloneErr)
	master := git(upstream, "rev-parse", "refs/heads/master")
	ahead := git(upstream, "commit-tree", master+"^{tree}", "-p", master, "-m", "upstream moved on")
	git(upstream, "update-ref", "refs/heads/master", ahead)
	t.Cleanup(test.MockVariableValue(&upstreamGit, "file://"+dir+"/"))
	local := gitrepo.RepoLocalPath(repo)
	dropBranch := func(branch string) { // the push through the hooks may have made it, see TestAnorakTaskBranch
		_ = gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments("refs/heads/" + branch).WithRepo(repo).Run(f.ctx)
	}
	defer func() { // the fixture's repo outlives the test
		for ref := range strings.FieldsSeq(git(local, "for-each-ref", "--format=%(refname)", agent.UpstreamRefPrefix)) {
			git(local, "update-ref", "-d", ref)
		}
	}()

	require.NoError(t, FetchRepoUpstream(f.ctx, nil, repo, time.Minute))
	assert.Equal(t, ahead, git(local, "rev-parse", agent.UpstreamRefPrefix+"heads/master"))
	assert.Equal(t, master, git(local, "rev-parse", "refs/heads/master"), "the repo's own branch stays")
	assert.Equal(t, git(upstream, "rev-parse", "refs/heads/branch2"), git(local, "rev-parse", agent.UpstreamRefPrefix+"heads/branch2"))
	row, has, err := anorak_model.GetAgentUpstream(f.ctx, repo.ID)
	require.NoError(t, err)
	require.True(t, has)
	assert.NotZero(t, row.FetchedUnix)
	assert.Empty(t, row.FetchError)
	assert.Empty(t, row.Kind, "fetched without a sign-in")

	later := git(upstream, "commit-tree", master+"^{tree}", "-p", ahead, "-m", "and on")
	git(upstream, "update-ref", "refs/heads/master", later)
	age := func() {
		_, err := db.GetEngine(f.ctx).Where("repo_id = ?", repo.ID).Cols("fetched_unix").Update(&anorak_model.AgentUpstream{FetchedUnix: 1})
		require.NoError(t, err)
	}
	age()
	planning := f.task(f.must(0, AgentCommand{Op: OpCreate, Title: "Plan", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "plan"}).Index)
	assert.Equal(t, ahead, git(local, "rev-parse", agent.UpstreamRefPrefix+"heads/master"), "planning starts no branch, so it fetches nothing")
	files, err := startFiles(f.ctx, repo, planning)
	require.NoError(t, err)
	assert.Equal(t, &api.AgentGitFiles{Of: "base", Name: "master", SHA: ahead, Upstream: true}, files, "the start as the refs stand: upstream's, as fetched, not its move since")
	_, start, err := newTaskBranch(f.ctx, repo, planning)
	require.NoError(t, err)
	assert.Equal(t, start, files.SHA, "the commit a build turn would start from without a newer fetch")
	index := f.must(0, AgentCommand{Op: OpCreate, Title: "Upstream", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "build", Mode: agent.PhaseBuild}).Index
	task := f.task(index)
	assert.Equal(t, later, task.BranchSHA, "a build fetches first, and the task starts from upstream's latest")
	assert.Equal(t, master, git(local, "rev-parse", "refs/heads/master"))
	dropBranch(task.Branch)

	git(upstream, "update-ref", "-d", "refs/heads/branch2")
	unrelated := git(upstream, "commit-tree", master+"^{tree}", "-m", "rewritten")
	git(upstream, "update-ref", "refs/heads/master", unrelated)
	age()
	index = f.must(0, AgentCommand{Op: OpCreate, Title: "Diverged", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "build", Mode: agent.PhaseBuild}).Index
	assert.Equal(t, unrelated, git(local, "rev-parse", agent.UpstreamRefPrefix+"heads/master"))
	assert.Empty(t, git(local, "for-each-ref", agent.UpstreamRefPrefix+"heads/branch2"), "pruned there")
	assert.NotEmpty(t, git(local, "for-each-ref", "refs/heads/branch2"), "never here")
	task = f.task(index)
	assert.Equal(t, master, task.BranchSHA, "a base that isn't behind upstream's stays the start")
	dropBranch(task.Branch)

	t.Cleanup(test.MockVariableValue(&upstreamGit, "file://"+filepath.Join(dir, "missing")+"/"))
	require.Error(t, FetchRepoUpstream(f.ctx, nil, repo, time.Minute))
	row, _, err = anorak_model.GetAgentUpstream(f.ctx, repo.ID)
	require.NoError(t, err)
	assert.Contains(t, row.FetchError, "git fetch")
	assert.Equal(t, unrelated, git(local, "rev-parse", agent.UpstreamRefPrefix+"heads/master"), "a failed fetch keeps what was fetched")
}
