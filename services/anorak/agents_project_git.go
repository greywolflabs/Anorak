// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	git_model "gitea.dev/models/git"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"

	lru "github.com/hashicorp/golang-lru/v2"
)

// projectGit is where the task's branch stands against its project's main branch, nil in a code repo.
func projectGit(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) (*api.AgentGitProject, error) {
	if project, err := anorak_model.IsProject(ctx, repo.ID); err != nil || !project {
		return nil, err
	}
	out := &api.AgentGitProject{State: "no_branch"}
	blocker, err := addBlocker(ctx, doer, perm, repo, task)
	if err != nil {
		return nil, err
	}
	if blocker != "no_branch" {
		out.Blocker = blocker
	}
	if a := task.Added; a != nil {
		out.Added = &api.AgentGitProjectAdd{Head: a.Head, Commit: a.Commit, Time: a.Time, Files: ToAPIProjectFiles(a.Files), OnClash: string(a.OnClash)}
	}
	if task.Branch == "" {
		return out, nil
	}
	if out.Head, err = taskBranchHead(ctx, repo, task.Branch); err != nil || out.Head == "" {
		return out, err
	}
	out.State = "unknown"
	out.CompareURL = ProjectCompareLink(repo, task.Index)
	branches, err := git_model.GetBranches(ctx, repo.ID, []string{task.Branch}, false)
	if err != nil {
		return nil, err
	}
	if len(branches) > 0 {
		out.ChangedAt = new(branches[0].UpdatedUnix.AsTime())
	}
	if out.Base, err = taskBranchHead(ctx, repo, repo.DefaultBranch); err != nil || out.Base == "" {
		return out, err
	}
	facts, err := loadProjectFacts(ctx, repo, out.Base, out.Head)
	switch {
	case err != nil:
		log.Error("projectGit: %s against %s in repo %d: %v", out.Head, out.Base, repo.ID, err)
	case facts.holds && (task.Added != nil || out.Head != task.BranchSHA):
		out.State = "added"
	case facts.holds || facts.same:
		out.State = "nothing"
	default:
		out.State, out.Files = "not_added", facts.files
	}
	return out, nil
}

// ToAPIProjectFiles is the counts as the API gives them.
func ToAPIProjectFiles(f agent.ProjectFiles) api.AgentProjectFiles {
	return api.AgentProjectFiles{Added: f.Added, Changed: f.Changed, Deleted: f.Deleted}
}

// projectFacts are what git says of a branch's head against the main branch's, which never changes for the pair.
type projectFacts struct {
	holds bool // the main branch has the head
	same  bool // merging the head would change nothing
	files int
}

var projectFactsCache = func() *lru.Cache[string, *projectFacts] {
	c, _ := lru.New[string, *projectFacts](256)
	return c
}()

func loadProjectFacts(ctx context.Context, repo *repo_model.Repository, base, head string) (*projectFacts, error) {
	key := fmt.Sprintf("%d:%s:%s", repo.ID, base, head)
	if f, ok := projectFactsCache.Get(key); ok {
		return f, nil
	}
	ctx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	defer cancel()
	f, err := computeProjectFacts(ctx, repo, base, head)
	if err == nil {
		projectFactsCache.Add(key, f)
	}
	return f, err
}

func computeProjectFacts(ctx context.Context, repo *repo_model.Repository, base, head string) (*projectFacts, error) {
	run := func(cmd *gitcmd.Command) (string, error) {
		out, _, err := cmd.WithRepo(repo).RunStdString(ctx)
		return strings.TrimSpace(out), err
	}
	from, err := git.MergeBase(ctx, repo, base, head)
	unrelated := errors.Is(err, util.ErrNotExist)
	if err != nil && !unrelated {
		return nil, err
	}
	if unrelated {
		from = base
	}
	if from == head {
		return &projectFacts{holds: true}, nil
	}
	out, err := run(gitcmd.NewCommand("diff-tree", "-r", "-z", "--name-only", "--no-renames").AddDynamicArguments(from, head))
	if err != nil {
		return nil, err
	}
	f := &projectFacts{files: strings.Count(out, "\x00")}
	if unrelated || !git.DefaultFeatures().SupportGitMergeTree {
		m, err := mergeForProject(ctx, repo, user_model.NewGhostUser(), "", 0, base, head, "")
		if err != nil {
			return nil, err
		}
		defer m.close()
		f.same = m.nothing
		return f, nil
	}
	merged, conflict, _, err := git.MergeTree(ctx, repo, base, head, from)
	if err != nil {
		return nil, err
	}
	now, err := run(gitcmd.NewCommand("rev-parse", "--verify").AddDynamicArguments(base + "^{tree}"))
	if err != nil {
		return nil, err
	}
	f.same = !conflict && merged == now
	return f, nil
}
