// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/git"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	"xorm.io/builder"
)

// StartSuggestion is a starter under a composer that starts a task: what it names, and the instruction it fills in.
type StartSuggestion struct {
	Kind   string `json:"kind"`
	Title  string `json:"title"`
	Prompt string `json:"prompt"`
}

// failedRun is a run that failed on the default branch, of Actions or of a pipeline.
type failedRun struct {
	name, link string
	created    timeutil.TimeStamp
}

// StartSuggestions are the starters a composer in the repo offers: its newest open issue and pull request and its
// default branch's newest failed run, each only for whom perm lets read it, then a question about the repo. One whose
// read fails is left out.
func StartSuggestions(ctx *context.Context, repo *repo_model.Repository, perm access_model.Permission) []StartSuggestion {
	locale := ctx.Locale
	out := []StartSuggestion{}
	if perm.CanRead(unit.TypeIssues) && repo.NumOpenIssues > 0 && !issuesTrackedElsewhere(ctx, repo) {
		if issue := newestOpenIssue(ctx, repo, false); issue != nil {
			out = append(out, StartSuggestion{
				Kind: locale.TrString("agents.workspace.suggest_issue", issue.Index), Title: issue.Title,
				Prompt: locale.TrString("agents.workspace.prompt_issue", issue.Index, issue.Title, issue.HTMLURL(ctx)),
			})
		}
	}
	if perm.CanRead(unit.TypePullRequests) && repo.NumOpenPulls > 0 {
		if pull := newestOpenIssue(ctx, repo, true); pull != nil {
			out = append(out, StartSuggestion{
				Kind: locale.TrString("agents.workspace.suggest_pull", pull.Index), Title: pull.Title,
				Prompt: locale.TrString("agents.workspace.prompt_pull", pull.Index, pull.Title, pull.HTMLURL(ctx)),
			})
		}
	}
	if run := newestFailedRun(ctx, repo, perm); run != nil {
		out = append(out, StartSuggestion{
			Kind: locale.TrString("agents.workspace.suggest_ci"), Title: locale.TrString("agents.workspace.suggest_ci_title", run.name),
			Prompt: locale.TrString("agents.workspace.prompt_ci", run.name, repo.DefaultBranch, run.link),
		})
	}
	return append(out, StartSuggestion{
		Kind: locale.TrString("agents.workspace.suggest_ask"), Title: locale.TrString("agents.workspace.suggest_ask_title", repo.Name),
		Prompt: locale.TrString("agents.workspace.prompt_ask", repo.Name),
	})
}

// issuesTrackedElsewhere reports whether the repo's issue pages send people to an external tracker, as they do when
// one is set beside the built-in tracker.
func issuesTrackedElsewhere(ctx *context.Context, repo *repo_model.Repository) bool {
	tracker, err := repo.GetUnit(ctx, unit.TypeExternalTracker)
	return err == nil && tracker.ExternalTrackerConfig().ExternalTrackerURL != ""
}

// newestOpenIssue is the top of the repo's open issues, or pull requests, as their list orders them.
func newestOpenIssue(ctx *context.Context, repo *repo_model.Repository, isPull bool) *issues_model.Issue {
	issue := new(issues_model.Issue)
	has, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repo.ID, "is_pull": isPull, "is_closed": false}).
		Desc("created_unix", "id").Get(issue)
	if err != nil {
		log.Error("Newest open issue of repo %d (pull: %t): %v", repo.ID, isPull, err)
	}
	if !has {
		return nil
	}
	issue.Repo = repo // its links are built from it
	return issue
}

// newestFailedRun is the newest of the default branch's failed Actions and pipeline runs, each for whom may read
// them, unless a later run of its workflow or trigger passed.
func newestFailedRun(ctx *context.Context, repo *repo_model.Repository, perm access_model.Permission) *failedRun {
	ref := git.RefNameFromBranch(repo.DefaultBranch).String()
	var newest *failedRun
	if setting.Actions.Enabled && !unit.TypeActions.UnitGlobalDisabled() && perm.CanRead(unit.TypeActions) { // as the Actions run pages check
		newest = newestFailedAction(ctx, repo, ref)
	}
	if isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID); err != nil {
		log.Error("IsPipelineRepo %d: %v", repo.ID, err)
	} else if !isCI && perm.CanRead(unit.TypeCode) {
		if run := newestFailedPipeline(ctx, repo, ref); run != nil && (newest == nil || run.created > newest.created) {
			newest = run
		}
	}
	return newest
}

func newestFailedAction(ctx *context.Context, repo *repo_model.Repository, ref string) *failedRun {
	ofRef := builder.Eq{"repo_id": repo.ID, "ref": ref, "is_scoped_run": false} // a pipeline's files fail as its run
	run := new(actions_model.ActionRun)
	has, err := db.GetEngine(ctx).Where(ofRef).And(builder.Eq{"status": actions_model.StatusFailure}).Desc("index").Get(run)
	if err == nil && has {
		has, err = db.GetEngine(ctx).Where(ofRef).And(builder.Eq{"workflow_id": run.WorkflowID, "status": actions_model.StatusSuccess}).
			And(builder.Gt{"`index`": run.Index}).Exist(new(actions_model.ActionRun))
		has = err == nil && !has
	}
	if err != nil {
		log.Error("Newest failed Actions run of repo %d: %v", repo.ID, err)
	}
	if !has {
		return nil
	}
	run.Repo = repo // its link is built from it
	return &failedRun{name: run.WorkflowID, link: run.HTMLURL(ctx), created: run.Created}
}

func newestFailedPipeline(ctx *context.Context, repo *repo_model.Repository, ref string) *failedRun {
	ofRef := builder.Eq{"repo_id": repo.ID, "ref": ref, "debug": false} // a debug run doesn't stand for its trigger
	run := new(anorak_model.Run)
	has, err := db.GetEngine(ctx).Where(ofRef).And(builder.Eq{"status": anorak_model.RunFailure}).Desc("id").Get(run)
	if err == nil && has {
		has, err = db.GetEngine(ctx).Where(ofRef).And(builder.Eq{"trigger_id": run.TriggerID, "status": anorak_model.RunSuccess}).
			And(builder.Gt{"id": run.ID}).Exist(new(anorak_model.Run))
		has = err == nil && !has
	}
	if err != nil {
		log.Error("Newest failed pipeline run of repo %d: %v", repo.ID, err)
	}
	if !has {
		return nil
	}
	return &failedRun{
		name:    anorak_service.StatusContext(run.TriggerName, false),
		link:    httplib.MakeAbsoluteURL(ctx, anorak_service.RunLink(repo, run.ID)),
		created: run.CreatedUnix,
	}
}
