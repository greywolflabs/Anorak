// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"slices"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"
)

// FleetTrialBranch is a branch of the fleet repository whose templates can be tried
type FleetTrialBranch struct {
	Name, Commit string
}

// FleetTrialBranches are the fleet repository's branches but its default one, newest first
func FleetTrialBranches(ctx context.Context) ([]FleetTrialBranch, error) {
	repo, gone, err := FleetRepo(ctx)
	if err != nil {
		return nil, err
	} else if repo == nil || gone {
		return nil, ErrFleetNoRepo
	}
	rows, err := db.Find[git_model.Branch](ctx, git_model.FindBranchOptions{
		ListOptions: db.ListOptionsAll, RepoID: repo.ID, ExcludeBranchNames: []string{repo.DefaultBranch},
		IsDeletedBranch: optional.Some(false),
	})
	if err != nil {
		return nil, err
	}
	out := make([]FleetTrialBranch, 0, len(rows))
	for _, b := range rows {
		out = append(out, FleetTrialBranch{Name: b.Name, Commit: b.CommitID})
	}
	return out, nil
}

// FleetTrialTemplate is a template on a branch; Changed when its files differ from the default branch's
type FleetTrialTemplate struct {
	Name    string `json:"name"`
	Changed bool   `json:"changed"`
}

// FleetTrialTemplates are a branch's templates at its head, the changed ones first
func FleetTrialTemplates(ctx context.Context, branch string) (head string, _ []FleetTrialTemplate, _ error) {
	repo, fleet, head, err := trialSource(ctx, branch)
	if err != nil {
		return head, nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return head, nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, head)
	if err != nil {
		return head, nil, err
	}
	base, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
	if err != nil && !git.IsErrNotExist(err) {
		return head, nil, err
	}
	entryID := func(c *git.Commit, path string) string {
		if c == nil {
			return ""
		}
		if e, err := c.GetTreeEntryByPath(ctx, gitRepo, path); err == nil {
			return e.ID.String()
		}
		return ""
	}
	out := make([]FleetTrialTemplate, 0, len(fleet.Templates))
	for _, t := range fleet.Templates {
		changed := false
		for _, p := range []string{runnerfleet.TemplatesDir + "/" + t.Name + ".yaml", runnerfleet.TemplatesDir + "/" + t.Name} {
			changed = changed || entryID(commit, p) != entryID(base, p)
		}
		out = append(out, FleetTrialTemplate{Name: t.Name, Changed: changed})
	}
	slices.SortStableFunc(out, func(a, b FleetTrialTemplate) int {
		if a.Changed != b.Changed {
			return util.Iif(a.Changed, -1, 1)
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return head, out, nil
}
