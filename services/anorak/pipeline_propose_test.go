// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const proposeBase = `name: build
on:
  workflow_call:
jobs:
  test:
    runs-on: anorak
    timeout-minutes: 30
    steps:
      - run: make test
  review:
    needs: [test]
    runs-on: anorak
    steps:
      - uses: anorak/agent@v1
        with:
          engine: claude
          effort: high
          prompt: Review it
`

func TestProposalSuggestions(t *testing.T) {
	file := "ci/build-test-deploy.yaml"
	cases := []struct {
		name, new, branch, title string
		changed                  []string
	}{
		{"one input", strings.Replace(proposeBase, "effort: high", "effort: xhigh", 1), "review-effort", "ci(review): change effort", []string{"review"}},
		{"two inputs", strings.Replace(strings.Replace(proposeBase, "effort: high", "effort: xhigh", 1), "Review it", "Review all", 1), "review", "ci(review): change effort and prompt", []string{"review"}},
		{"job key", strings.Replace(proposeBase, "timeout-minutes: 30", "timeout-minutes: 45", 1), "test-timeout-minutes", "ci(test): change timeout-minutes", []string{"test"}},
		{"step", strings.Replace(proposeBase, "make test", "make check", 1), "test-steps", "ci(test): change steps", []string{"test"}},
		{"added", proposeBase + "  lint:\n    runs-on: anorak\n    steps:\n      - run: make lint\n", "lint", "ci(build-test-deploy): add the lint node", []string{"lint"}},
		{"removed", strings.Split(proposeBase, "  review:")[0], "review", "ci(build-test-deploy): remove the review node", []string{"review"}},
		{"two nodes", strings.Replace(strings.Replace(proposeBase, "effort: high", "effort: xhigh", 1), "make test", "make check", 1), "build-test-deploy", "ci(build-test-deploy): change test and review", []string{"test", "review"}},
		{"file level", strings.Replace(proposeBase, "name: build", "name: builds", 1), "build-test-deploy", "ci(build-test-deploy): update build-test-deploy.yaml", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ch := changedNodes(file, []byte(proposeBase), []byte(c.new))
			assert.Equal(t, c.branch, branchSlug(file, ch))
			assert.Equal(t, c.title, proposalTitle(file, ch))
			if c.changed == nil {
				c.changed = []string{}
			}
			assert.Equal(t, c.changed, ch.ids())
		})
	}
}

func TestProposalNames(t *testing.T) {
	assert.Equal(t, "nd-x", slug("Änd X"))
	assert.Equal(t, "change", branchSlug("ci/€€.yaml", fileChanges{Nodes: []nodeChange{{ID: "_", Keys: []string{"€"}}}}))
	assert.Len(t, slug(strings.Repeat("a", 100)), maxBranchSlug)
	assert.Equal(t, "ci(pipelines): update (((.yaml", proposalTitle("ci/(((.yaml", fileChanges{FileLevel: true}))
	assert.Equal(t, "ci(b): edit the b node", proposalTitle("f.yaml", fileChanges{Nodes: []nodeChange{{ID: "b", Keys: []string{"1", "2", "3", "4"}}}}))
	assert.Equal(t, "ci(f): change 4 nodes", proposalTitle("f.yaml", fileChanges{Nodes: []nodeChange{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}}))
	assert.Equal(t, "review", findingNode("jobs.review.with.effort"))
	assert.Equal(t, "test", findingNode("jobs.test.steps[0].run"))
	assert.Empty(t, findingNode("on.push"))
}

func TestClassifyTrigger(t *testing.T) {
	tr := func(refType anorak_model.CIRefType, ref string) *anorak_model.Trigger {
		return &anorak_model.Trigger{Name: "build", CIRefType: refType, CIRef: ref}
	}
	assert.Equal(t, ProposalTrigger{Repo: "acme/app", Trigger: "build", Kind: "same_branch", Ref: "main"}, classifyTrigger("acme/app", tr(anorak_model.CIRefBranch, ""), "", "main", "main"))
	assert.Equal(t, "same_branch", classifyTrigger("a/b", tr(anorak_model.CIRefBranch, "dev"), "", "dev", "main").Kind)
	assert.Equal(t, ProposalTrigger{Repo: "a/b", Trigger: "build", Kind: "other_branch", Ref: "release"}, classifyTrigger("a/b", tr(anorak_model.CIRefBranch, "release"), "", "main", "main"))
	assert.Equal(t, "other_branch", classifyTrigger("a/b", tr(anorak_model.CIRefBranch, ""), "", "dev", "main").Kind)
	assert.Equal(t, ProposalTrigger{Repo: "a/b", Trigger: "build", Via: "ci/build.yaml", Kind: "tag", Ref: "v1.2"}, classifyTrigger("a/b", tr(anorak_model.CIRefTag, "v1.2"), "ci/build.yaml", "main", "main"))
	assert.Equal(t, "newest_tag", classifyTrigger("a/b", tr(anorak_model.CIRefNewestTag, "v*"), "", "main", "main").Kind)
}

func TestDropProposalBranchKeepsOpenPull(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	gitRepo, err := git.OpenRepository(ctx, repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	head, err := gitRepo.GetBranchCommitID(ctx, repo.DefaultBranch)
	require.NoError(t, err)
	_, _, err = gitcmd.NewCommand("update-ref").AddDynamicArguments(git.BranchPrefix+"fleet/x", head).WithRepo(repo).RunStdString(ctx)
	require.NoError(t, err)
	issue := &issues_model.Issue{RepoID: repo.ID, Index: 1000, PosterID: doer.ID, IsPull: true, Title: "someone else's"}
	require.NoError(t, db.Insert(ctx, issue))
	require.NoError(t, db.Insert(ctx, &issues_model.PullRequest{
		IssueID: issue.ID, Index: issue.Index, HeadRepoID: repo.ID, HeadBranch: "fleet/x", BaseRepoID: repo.ID, BaseBranch: repo.DefaultBranch,
		Flow: issues_model.PullRequestFlowGithub,
	}))

	cause := errors.New("the pull request didn't open")
	assert.Equal(t, cause, dropProposalBranch(ctx, doer, repo, gitRepo, "fleet/x", head, cause))
	assert.True(t, gitRepo.IsBranchExist(ctx, "fleet/x"), "an open pull request uses it")
}

func TestCommitOnBranchRefusesMovedBranch(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	gitRepo, err := git.OpenRepository(ctx, repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	head, err := gitRepo.GetBranchCommitID(ctx, "branch2")
	require.NoError(t, err)
	checked, err := gitRepo.GetBranchCommitID(ctx, repo.DefaultBranch) // what the changes were checked at, not the head now
	require.NoError(t, err)

	files := []ProposalFile{{Path: "pipelines/x.yaml", Op: "create", Content: []byte("on: push\n")}}
	pushed := func(context.Context) error { return errors.New("it got as far as the push") }
	_, err = commitOnBranch(ctx, doer, repo, "branch2", "ci: add x", checked, files, pushed)
	refused, ok := errors.AsType[*ProposalRefused](err)
	require.True(t, ok, "%v", err)
	assert.Contains(t, refused.Message, "branch2 moved on")
	after, err := gitRepo.GetBranchCommitID(ctx, "branch2")
	require.NoError(t, err)
	assert.Equal(t, head, after)
}

func TestAddPushError(t *testing.T) {
	moved := errors.New("moved")
	assert.Equal(t, moved, addPushError(&git.ErrPushOutOfDate{}, moved))
	assert.Equal(t, moved, addPushError(&git.ErrPushRejected{StdErr: " ! [rejected]        abc -> b (fetch first)\n"}, moved))
	hook := &git.ErrPushRejected{StdErr: "remote: b is protected\n ! [remote rejected] abc -> b (pre-receive hook declined)\n"}
	hook.GenerateMessage()
	assert.Equal(t, &ProposalRefused{Message: "the repository refused the commit: b is protected"}, addPushError(hook, moved))
	other := errors.New("disk full")
	assert.Equal(t, other, addPushError(other, moved))
}

func TestForkFor(t *testing.T) {
	unittest.PrepareTestEnv(t)
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	fork, why, err := ForkFor(ctx, doer, repo)
	require.NoError(t, err)
	assert.Empty(t, why)
	assert.Equal(t, &ProposalFork{Repo: "user4/repo1"}, fork)

	defer test.MockVariableValue(&setting.Repository.AllowForkWithoutMaximumLimit, false)()
	doer.MaxRepoCreation = 0
	_, why, err = ForkFor(ctx, doer, repo)
	require.NoError(t, err)
	assert.Equal(t, errRepoLimit, why)
	doer.MaxRepoCreation = -1

	require.NoError(t, db.Insert(ctx, &user_model.Blocking{BlockerID: repo.OwnerID, BlockeeID: doer.ID}))
	_, why, err = ForkFor(ctx, doer, repo)
	require.NoError(t, err)
	assert.Equal(t, "the repository's owner blocked you", why)
}
