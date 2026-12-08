// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/optional"
	repo_module "gitea.dev/modules/repository"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	release_service "gitea.dev/services/release"
	repo_service "gitea.dev/services/repository"
)

// The API of the everyday and pipeline pages Gitea has no API for:
// label templates, deleted branches, watch options, approving every waiting run of a commit.

const (
	restoreBranchPath = "/repos/{o}/{r}/deleted_branches/{id}/restore"
	approveChecksPath = "/repos/{o}/{r}/actions/approve-all-checks"
)

// LoadLabelTemplate adds a label template's labels to a repository or an organization (the other ID 0). Unlike the
// page, labels whose name it already has are left out, so loading twice adds nothing.
func LoadLabelTemplate(ctx context.Context, repoID, orgID int64, name string) ([]*issues_model.Label, error) {
	list, err := repo_module.LoadTemplateLabelsByDisplayName(name)
	if err != nil {
		return nil, agentErr(http.StatusNotFound, "not_found", "no label template %q: GET /api/v1/label/templates lists them", name)
	}
	var have []*issues_model.Label
	if orgID != 0 {
		have, err = issues_model.GetLabelsByOrgID(ctx, orgID, "", db.ListOptions{})
	} else {
		have, err = issues_model.GetLabelsByRepoID(ctx, repoID, "", db.ListOptions{})
	}
	if err != nil {
		return nil, err
	}
	added := []*issues_model.Label{}
	for _, l := range list {
		if slices.ContainsFunc(have, func(h *issues_model.Label) bool { return h.Name == l.Name }) {
			continue
		}
		added = append(added, &issues_model.Label{
			RepoID: repoID, OrgID: orgID, Name: l.Name, Exclusive: l.Exclusive, ExclusiveOrder: l.ExclusiveOrder,
			Description: l.Description, Color: l.Color,
		})
	}
	if len(added) == 0 {
		return added, nil
	}
	return added, issues_model.NewLabels(ctx, added...)
}

// GenerateReleaseNotes builds release notes as the new release page's button does; its own refusals answer 422.
func GenerateReleaseNotes(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, opt api.GenerateReleaseNotesOption, tr util.ErrorLocaleTranslator) (string, error) {
	content, err := release_service.GenerateReleaseNotes(ctx, repo, gitRepo, release_service.GenerateReleaseNotesOptions{
		TagName: opt.TagName, TagTarget: opt.Target, PreviousTag: opt.PreviousTag,
	})
	if errTr := util.ErrorAsTranslatable(err); errTr != nil {
		return "", agentErr(http.StatusUnprocessableEntity, "invalid", "%s", errTr.Translate(tr))
	}
	return content, err
}

// DeletedBranchesOf lists a page of the repository's deleted branches, newest first, and how many there are.
func DeletedBranchesOf(ctx context.Context, repo *repo_model.Repository, opts db.ListOptions) ([]api.DeletedBranch, int64, error) {
	branches, total, err := db.FindAndCount[git_model.Branch](ctx, git_model.FindBranchOptions{
		ListOptions: opts, RepoID: repo.ID, IsDeletedBranch: optional.Some(true), OrderBy: "deleted_unix DESC",
	})
	if err != nil {
		return nil, 0, err
	}
	if err := git_model.BranchList(branches).LoadDeletedBy(ctx); err != nil {
		return nil, 0, err
	}
	out := make([]api.DeletedBranch, 0, len(branches))
	for _, b := range branches {
		by := ""
		if b.DeletedBy != nil {
			by = b.DeletedBy.Name
		}
		out = append(out, api.DeletedBranch{ID: b.ID, Name: b.Name, CommitSHA: b.CommitID, DeletedBy: by, DeletedAt: b.DeletedUnix.AsTime()})
	}
	return out, total, nil
}

// RestoreDeletedBranch makes a deleted branch again at the commit it had, as the branches page's Restore does,
// through the same push as creating a branch, so branch rules and push hooks apply.
func RestoreDeletedBranch(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, gitRepo *git.Repository, id int64) (string, error) {
	b, err := git_model.GetDeletedBranchByID(ctx, repo.ID, id)
	if errors.Is(err, util.ErrNotExist) {
		return "", agentErr(http.StatusNotFound, "not_found", "%s has no deleted branch %d", repo.FullName(), id)
	} else if err != nil {
		return "", err
	}
	if err := repo_service.CreateNewBranchFromCommit(ctx, doer, repo, gitRepo, b.CommitID, b.Name); err != nil {
		switch {
		case git_model.IsErrBranchAlreadyExists(err), git.IsErrPushOutOfDate(err), git_model.IsErrBranchNameConflict(err), release_service.IsErrTagAlreadyExists(err):
			return "", agentErr(http.StatusConflict, "conflict", "%s already has a branch or tag named %s", repo.FullName(), b.Name)
		}
		if rejected, ok := errors.AsType[*git.ErrPushRejected](err); ok {
			return "", agentErr(http.StatusForbidden, "refused", "%s", rejected.Message)
		}
		return "", err
	}
	return b.Name, nil
}

const (
	watchWatch       = "watch"
	watchParticipate = "participate"
	watchIgnore      = "ignore"
	watchCustom      = "custom"
)

// RepoWatchOf answers how a user watches a repository, as the Watch menu shows it.
func RepoWatchOf(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (*api.RepoWatchOptions, error) {
	w, err := repo_model.GetWatch(ctx, doer.ID, repo.ID)
	if err != nil {
		return nil, err
	}
	out := &api.RepoWatchOptions{Mode: watchParticipate}
	switch w.Mode {
	case repo_model.WatchModeDont:
		out.Mode = watchIgnore
	case repo_model.WatchModeNormal, repo_model.WatchModeAuto:
		out.Mode = watchWatch
	case repo_model.WatchModeCustom:
		out.Mode = watchCustom
	}
	if repo_model.IsWatchModeWatching(w.Mode) {
		out.Issues, out.PullRequests, out.Releases = w.IncludeIssues, w.IncludePullRequests, w.IncludeReleases
	}
	return out, nil
}

// SetRepoWatch watches a repository as the Watch menu does. Unlike the menu, someone the owner blocked can't start
// watching, as with PUT /subscription.
func SetRepoWatch(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, opt api.RepoWatchOptions) error {
	opts := repo_model.WatchOptions{}
	switch opt.Mode {
	case watchWatch:
		opts = repo_model.WatchOptions{Mode: repo_model.WatchModeNormal, WatchPullRequests: true, WatchIssues: true, WatchReleases: true}
	case watchParticipate:
		opts.Mode = repo_model.WatchModeNone
	case watchIgnore:
		opts.Mode = repo_model.WatchModeDont
	case watchCustom:
		opts = repo_model.WatchOptions{Mode: repo_model.WatchModeCustom, WatchPullRequests: opt.PullRequests, WatchIssues: opt.Issues, WatchReleases: opt.Releases}
	default:
		return agentErr(http.StatusUnprocessableEntity, "invalid", "mode is watch, participate, ignore or custom")
	}
	if opt.Mode != watchCustom && (opt.Issues || opt.PullRequests || opt.Releases) {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "pick events with mode custom")
	}
	if repo_model.IsWatchModeWatching(opts.Mode) && user_model.IsUserBlockedBy(ctx, doer, repo.OwnerID) {
		return agentErr(http.StatusForbidden, "refused", "the owner of %s blocked you", repo.FullName())
	}
	return repo_model.WatchRepoWithOptions(ctx, doer, repo, opts)
}

// waitingRunsOfCommit are the commit's Actions runs that wait for approval, by ID.
func waitingRunsOfCommit(ctx context.Context, repoID int64, sha string) ([]*actions_model.ActionRun, error) {
	runs, err := db.Find[actions_model.ActionRun](ctx, actions_model.FindRunOptions{RepoID: repoID, CommitSHA: sha})
	if err != nil {
		return nil, err
	}
	runs = slices.DeleteFunc(runs, func(r *actions_model.ActionRun) bool { return !r.IsAwaitingApproval() })
	slices.SortFunc(runs, func(a, b *actions_model.ActionRun) int { return cmp.Compare(a.ID, b.ID) })
	return runs, nil
}

func runIDs(runs []*actions_model.ActionRun) []int64 {
	ids := make([]int64, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	return ids
}

// ApproveWaitingChecks approves every Actions run of a commit that waits for approval, as the pull request's
// "Approve all" does, each the way POST .../runs/{run}/approve approves it: a pipeline trigger's run through its
// trigger run. Given runIDs, it refuses when the runs waiting now differ. It answers the runs it approved.
func ApproveWaitingChecks(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, sha string, want []int64) ([]int64, error) {
	if repo.IsArchived {
		return nil, agentErr(http.StatusForbidden, "refused", "the repository is archived")
	}
	runs, err := waitingRunsOfCommit(ctx, repo.ID, sha)
	if err != nil {
		return nil, err
	}
	ids := runIDs(runs)
	if want != nil && !slices.Equal(ids, slices.Sorted(slices.Values(want))) {
		return nil, agentErr(http.StatusConflict, "conflict", "the runs waiting for approval changed: now %v", ids)
	}
	var plain []int64
	approvedTrigger := map[int64]bool{}
	for _, r := range runs {
		run, ok, err := RunOfActionRun(ctx, r)
		if err != nil {
			return nil, err
		}
		switch {
		case !ok:
			plain = append(plain, r.ID)
		case !approvedTrigger[run.ID]:
			approvedTrigger[run.ID] = true
			if err := ApproveRun(ctx, repo, doer, run); err != nil {
				return nil, err
			}
		}
	}
	if len(plain) > 0 {
		if _, err := actions_service.ApproveRuns(ctx, repo, doer, plain); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// deletedBranchCardState names the deleted branch a restore card is about.
func deletedBranchCardState(ctx context.Context, repoID int64, id string) ([]string, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, errAskNotFound("the deleted branch")
	}
	b, err := git_model.GetDeletedBranchByID(ctx, repoID, n)
	if errors.Is(err, util.ErrNotExist) {
		return nil, errAskNotFound("the deleted branch")
	} else if err != nil {
		return nil, err
	}
	return []string{fmt.Sprintf("Branch %s at %s, deleted %s", b.Name, shortSHA(b.CommitID), b.DeletedUnix.AsTime().UTC().Format("2006-01-02 15:04 UTC"))}, nil
}

// approveChecksCardState lists the runs an approve-all card approves and pins them as run_ids.
func approveChecksCardState(ctx context.Context, repoID int64, body map[string]any) ([]string, []int64, error) {
	sha, _ := body["commit_sha"].(string)
	if sha == "" {
		return nil, nil, agentErr(http.StatusUnprocessableEntity, "invalid", "commit_sha is required")
	}
	runs, err := waitingRunsOfCommit(ctx, repoID, sha)
	if err != nil {
		return nil, nil, err
	}
	if len(runs) == 0 {
		return nil, nil, agentErr(http.StatusConflict, "conflict", "no Actions run of commit %s waits for approval", shortSHA(sha))
	}
	touches := make([]string, 0, len(runs))
	for _, r := range runs {
		starter := "someone"
		if _, u, err := user_model.GetPossibleUserByID(ctx, r.TriggerUserID); err == nil && u != nil {
			starter = u.Name
		}
		touches = append(touches, fmt.Sprintf("Run %d %s, started by %s", r.ID, strconv.Quote(cutWords(r.Title, 80)), starter))
	}
	return touches, runIDs(runs), nil
}
