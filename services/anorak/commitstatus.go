// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/glob"
	"gitea.dev/modules/log"
	pull_service "gitea.dev/services/pull"
	commitstatus_service "gitea.dev/services/repository/commitstatus"
)

// createStatus is replaced in tests, which have no git repo to post against.
var createStatus = commitstatus_service.CreateCommitStatus

// RunLink is the page of a run, which its commit status links to.
func RunLink(repo *repo_model.Repository, id int64) string {
	return fmt.Sprintf("%s/triggers/runs/%d", repo.Link(), id)
}

// StatusContext is the commit status context of a run of the trigger named name.
func StatusContext(name string, debug bool) string {
	if debug {
		return "anorak/" + name + " (debug)"
	}
	return "anorak/" + name
}

// postSkippedStatuses posts skipped for each trigger whose filters left the commit out and whose status is a required
// check, so a pull request it does not apply to can merge. A commit that already has the trigger's status keeps it, since
// another event ran the trigger on it, and one status name serves every event.
func postSkippedStatuses(ctx context.Context, repo *repo_model.Repository, sha string, triggers []*anorak_model.Trigger) {
	if len(triggers) == 0 {
		return
	}
	rules, err := git_model.FindRepoProtectedBranchRules(ctx, repo.ID)
	if err != nil {
		log.Error("%s protected branch rules of %s: %v", logPrefix, repo.FullName(), err)
		return
	}
	required, err := pull_service.EffectiveRequiredContexts(ctx, repo, rules...)
	if err != nil {
		log.Error("%s required statuses of %s: %v", logPrefix, repo.FullName(), err)
		return
	}
	globs := make([]glob.Glob, 0, len(required))
	for _, pattern := range required {
		if g, err := glob.Compile(pattern); err == nil { // a bad pattern matches nothing, as for the merge check
			globs = append(globs, g)
		}
	}
	if len(globs) == 0 {
		return
	}
	statuses, err := git_model.GetLatestCommitStatus(ctx, repo.ID, sha, db.ListOptionsAll)
	if err != nil {
		log.Error("%s statuses of %s@%s: %v", logPrefix, repo.FullName(), sha, err)
		return
	}
	for _, t := range triggers {
		name := StatusContext(t.Name, false)
		if !slices.ContainsFunc(globs, func(g glob.Glob) bool { return g.Match(name) }) ||
			slices.ContainsFunc(statuses, func(s *git_model.CommitStatus) bool { return s.Context == name }) {
			continue
		}
		if err := createStatus(ctx, repo, user_model.NewGunterUser(), sha, &git_model.CommitStatus{
			State: commitstatus.CommitStatusSkipped, Context: name, Description: "Skipped by the trigger's filters", TargetURL: repo.Link() + "/pipelines",
		}); err != nil {
			log.Error("%s skipped status of trigger %d: %v", logPrefix, t.ID, err)
		}
	}
}

// postRunStatus posts the run's one commit status, named by StatusContext, unless it has none. Failing to post is logged, not returned,
// since the run itself is already recorded.
func postRunStatus(ctx context.Context, run *anorak_model.Run, state commitstatus.CommitStatusState, description string) {
	if run.NoStatus {
		return
	}
	repo, err := repo_model.GetRepositoryByID(ctx, run.RepoID)
	if err != nil {
		log.Error("%s status of run %d: %v", logPrefix, run.ID, err)
		return
	}
	targetURL := RunLink(repo, run.ID)
	if err := createStatus(ctx, repo, user_model.NewGunterUser(), run.CommitSHA, &git_model.CommitStatus{
		State: state, Context: StatusContext(run.TriggerName, run.Debug), Description: description, TargetURL: targetURL,
	}); err != nil {
		log.Error("%s status of run %d: %v", logPrefix, run.ID, err)
	}
}
