// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// maxBaseRenames bounds the rename chain currentBase follows.
const maxBaseRenames = 10

// addedPullBody is the whole body of an added repo's pull request in the more-open case, which says nothing of home.
const addedPullBody = "Changes from an Anorak task"

var errNoPullToRecord = agentErr(http.StatusConflict, "not_ready", "the task has no pull request to record")

// homeTaskPull is taskPull for Open pull request's record; unit tests stand in for it.
var homeTaskPull = taskPull

// TaskRepoPull is an added repo's pull request as Open pull request answers it, for one reader.
type TaskRepoPull struct {
	Repo    string // its full name now, or as added once gone
	PRIndex int64  // only for a reader of its pull requests
	Reason  string // why this call opened none, when it has none
}

// currentBase is base by its name now: base while that branch exists, else where its renames led to a branch that
// does, else base as it was.
func currentBase(ctx context.Context, repo *repo_model.Repository, base string) (string, error) {
	name := base
	for range maxBaseRenames + 1 {
		if exists, err := git_model.IsBranchExist(ctx, repo.ID, name); err != nil || exists {
			return name, err
		}
		renamed, has, err := git_model.FindRenamedBranch(ctx, repo.ID, name)
		if err != nil || !has {
			return base, err
		}
		name = renamed.To
	}
	return base, nil
}

// isBranchPull reports whether pr is from branch to base (by its name now) inside repo, as a task's pull request is.
func isBranchPull(ctx context.Context, repo *repo_model.Repository, branch, base string, pr *issues_model.PullRequest) (bool, error) {
	if pr.HeadRepoID != repo.ID || pr.BaseRepoID != repo.ID || pr.HeadBranch != branch || pr.Flow != issues_model.PullRequestFlowGithub {
		return false, nil
	}
	now, err := currentBase(ctx, repo, base)
	return pr.BaseBranch == now, err
}

// rowPull is the row's pull request in its added repo, by taskPull's rules against the base's name now, nil when the
// one found isn't from the row's branch to that base.
func rowPull(ctx context.Context, added *repo_model.Repository, row *anorak_model.AgentTaskRepo) (*issues_model.PullRequest, error) {
	base, err := currentBase(ctx, added, row.BaseBranch)
	if err != nil {
		return nil, err
	}
	pr, has, err := branchPull(ctx, added, row.Branch, base, row.PRIndex)
	if err != nil || !has {
		return nil, err
	}
	ok, err := isBranchPull(ctx, added, row.Branch, row.BaseBranch, pr)
	if err == nil && !ok && row.PRIndex != 0 { // the recorded one was retargeted
		if pr, has, err = branchPull(ctx, added, row.Branch, base, 0); err == nil && has {
			ok, err = isBranchPull(ctx, added, row.Branch, row.BaseBranch, pr)
		}
	}
	if err != nil || !ok {
		return nil, err
	}
	pr.BaseRepo, pr.HeadRepo = added, added
	return pr, nil
}

// rowPullHolds reports whether the row's pull request keeps it from opening another: an open one does, and a merged
// one while the branch holds nothing since.
func rowPullHolds(ctx context.Context, added *repo_model.Repository, row *anorak_model.AgentTaskRepo, pr *issues_model.PullRequest) bool {
	if !pr.Issue.IsClosed {
		return true
	}
	if !pr.HasMerged {
		return false
	}
	head, _ := revParseCommit(ctx, added, git.BranchPrefix+row.Branch)
	prHead, _ := revParseCommit(ctx, added, pr.GetGitHeadRefName())
	base, _ := revParseCommit(ctx, added, git.BranchPrefix+pr.BaseBranch)
	return !movedPast(ctx, added, head, prHead, base)
}

// currentTaskRepos are the task's rows not removed, none while the switch is off.
func currentTaskRepos(ctx context.Context, home *repo_model.Repository, index int64) ([]*anorak_model.AgentTaskRepo, error) {
	if !addedReposOn() {
		return nil, nil
	}
	task, has, err := anorak_model.GetAgentTask(ctx, home.ID, index)
	if err != nil || !has {
		return nil, err
	}
	rows, err := anorak_model.ListAgentTaskRepos(ctx, task.ID)
	return slices.DeleteFunc(rows, func(r *anorak_model.AgentTaskRepo) bool { return r.Removed }), err
}

// openPullsAcross opens a pull request in home and in every added repo with work, after the task's own checks, which
// alone fail the call. Each repo that got none says why in reasons, and the next repo is tried all the same. It
// answers home's refusal, for the call to answer when no repo has a pull request.
func openPullsAcross(ctx context.Context, doer *user_model.User, perm access_model.Permission, home *repo_model.Repository, index int64, reasons map[int64]string) (*AgentError, error) {
	task, err := GetAgentTask(ctx, home, index)
	if err != nil {
		return nil, err
	}
	if err := openPullChecks(ctx, doer, perm, home, task); err != nil {
		return nil, err
	}
	var homeRefusal *AgentError
	if err := ensureHomePull(ctx, doer, home, task); err != nil {
		reasons[home.ID] = reasonOf(err, "home", home.ID, index)
		errors.As(err, &homeRefusal)
		if homeRefusal != nil && homeRefusal.Status >= http.StatusInternalServerError {
			homeRefusal = nil
		}
	}
	rows, err := currentTaskRepos(ctx, home, index)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if reason := ensureAddedPull(ctx, doer, home, task, row); reason != "" {
			reasons[row.AddedRepoID] = reason
		}
	}
	return homeRefusal, nil
}

// reasonOf is a refusal's code, or error for anything else, which is logged.
func reasonOf(err error, what string, repoID, index int64) string {
	var refused *AgentError
	if errors.As(err, &refused) && refused.Status < http.StatusInternalServerError {
		return refused.Code
	}
	log.Error("open pull request of task %d in %s repo %d: %v", index, what, repoID, err)
	return "error"
}

// ensureAddedPull opens the row's pull request in its added repo unless one stands, and records it, under the row's
// lifecycle lock, so a removal waits. It answers why there is none, or empty.
func ensureAddedPull(ctx context.Context, doer *user_model.User, home *repo_model.Repository, task *anorak_model.AgentTask, read *anorak_model.AgentTaskRepo) string {
	reason := ""
	err := globallock.LockAndDo(ctx, taskRepoLockKey(home.ID, task.Index, read.AddedRepoID), func(ctx context.Context) error {
		row, has, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, read.AddedRepoID)
		if err != nil || !has || row.Removed {
			reason = "removed"
			return err
		}
		switch row.State {
		case anorak_model.TaskRepoReady:
		case anorak_model.TaskRepoCollision, anorak_model.TaskRepoMissing:
			reason = string(row.State)
			return nil
		default:
			reason = "not_ready"
			return nil
		}
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if repo_model.IsErrRepoNotExist(err) {
			reason = "gone"
			return nil
		} else if err != nil {
			return err
		}
		if refused, err := addedRepoRefusal(ctx, doer, home, added); err != nil || refused != nil {
			if refused != nil {
				reason = refused.Code
			}
			return err
		}
		if perm, err := access_model.GetDoerRepoPermission(ctx, added, doer); err != nil {
			return err
		} else if !perm.CanWrite(unit_model.TypePullRequests) {
			reason = "no_pulls"
			return nil
		}
		pr, err := rowPull(ctx, added, row)
		if err != nil {
			return err
		}
		if pr == nil || !rowPullHolds(ctx, added, row, pr) {
			title, body := addedPullText(home, task, row)
			base, err := currentBase(ctx, added, row.BaseBranch)
			if err != nil {
				return err
			}
			if err := newTaskPull(ctx, doer, added, row.Branch, base, title, body); err != nil {
				return err
			}
			if pr, err = rowPull(ctx, added, row); err != nil || pr == nil {
				return err
			}
		}
		return recordAddedPull(ctx, home, task.Index, row, pr, doer.ID)
	})
	if err != nil {
		return reasonOf(err, "added", read.AddedRepoID, task.Index)
	}
	return reason
}

// addedPullText is the title and body the server writes for an added repo's pull request: the task's title and link,
// or in the more-open case the generic name and a line that says nothing of home.
func addedPullText(home *repo_model.Repository, task *anorak_model.AgentTask, row *anorak_model.AgentTaskRepo) (string, string) {
	if row.PublicName != "" {
		return pullTitle(row.PublicName, row.Branch), addedPullBody
	}
	return pullTitle(task.Title, row.Branch), "Opened from Anorak task " + taskLink(home, task.Index)
}

// recordAddedPull writes repo_pr.opened for pr, as actorID, unless the row was removed or re-added since it was read,
// already has it, or keeps the one it has. It takes only home's lock: the notifier calls it inside a pull request's
// opening, which may hold the row's lifecycle lock.
func recordAddedPull(ctx context.Context, home *repo_model.Repository, index int64, read *anorak_model.AgentTaskRepo, pr *issues_model.PullRequest, actorID int64) error {
	data, err := json.Marshal(agent.RepoPROpened{RepoID: read.AddedRepoID, Index: pr.Index})
	if err != nil {
		return err
	}
	_, err = appendAgentTask(ctx, home, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		row, ok, err := sameRow(ctx, task, read)
		if err != nil || !ok || row.PRIndex == pr.Index {
			return &writePlan{done: true}, err
		}
		if pr.Issue == nil {
			if err := pr.LoadIssue(ctx); err != nil {
				return nil, err
			}
		}
		if !pullStands(pr) {
			return &writePlan{done: true}, nil
		}
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if err != nil {
			return &writePlan{done: true}, util.Iif(repo_model.IsErrRepoNotExist(err), nil, err)
		}
		if ok, err := isBranchPull(ctx, added, row.Branch, row.BaseBranch, pr); err != nil || !ok {
			return &writePlan{done: true}, err
		}
		if row.PRIndex != 0 {
			if keeps, err := rowRecordedKeeps(ctx, added, row, pr.Index); err != nil || keeps {
				return &writePlan{done: true}, err
			}
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindRepoPROpened, Actor: agent.Actor{Type: agent.ActorUser, UserID: actorID}, Data: data}}}, nil
	})
	return err
}

// rowRecordedKeeps is recordedKeeps for a row, where a recorded pull request since retargeted keeps nothing.
func rowRecordedKeeps(ctx context.Context, added *repo_model.Repository, row *anorak_model.AgentTaskRepo, next int64) (bool, error) {
	recorded, err := addedMember(ctx, added, row)
	if err != nil || recorded == nil {
		return false, err
	}
	if err := recorded.LoadIssue(ctx); err != nil {
		return false, err
	}
	return keepsTask(recorded, next), nil
}

// sameRow is the task's row read was, still current and on the same branch, read again under home's lock.
func sameRow(ctx context.Context, task *anorak_model.AgentTask, read *anorak_model.AgentTaskRepo) (*anorak_model.AgentTaskRepo, bool, error) {
	if task == nil || task.ID != read.TaskID {
		return nil, false, nil
	}
	row, has, err := anorak_model.GetAgentTaskRepo(ctx, read.TaskID, read.AddedRepoID)
	if err != nil || !has || row.Removed || row.Branch != read.Branch {
		return nil, false, err
	}
	return row, true, nil
}

// recordAddedPullOf records pr as the pull request of the task whose added repo branch it is from, as a person by hand
// or an agent's tea opens one, and as the server's own open finds it.
func recordAddedPullOf(ctx context.Context, pr *issues_model.PullRequest) error {
	if !addedReposOn() || pr.HeadRepoID != pr.BaseRepoID || pr.Flow != issues_model.PullRequestFlowGithub {
		return nil
	}
	rows, err := anorak_model.ListAgentTaskReposOfBranch(ctx, pr.BaseRepoID, pr.HeadBranch)
	if err != nil {
		return err
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	for _, row := range rows {
		home, task, err := rowTask(ctx, row)
		if err != nil || task == nil {
			return err
		}
		if err := recordAddedPull(ctx, home, task.Index, row, pr, pr.Issue.PosterID); err != nil {
			return err
		}
	}
	return nil
}

// rowTask is the row's home repo and task, nil when either is gone.
func rowTask(ctx context.Context, row *anorak_model.AgentTaskRepo) (*repo_model.Repository, *anorak_model.AgentTask, error) {
	home, err := repo_model.GetRepositoryByID(ctx, row.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, nil, nil
	} else if err != nil {
		return nil, nil, err
	}
	task, has, err := db.GetByID[anorak_model.AgentTask](ctx, row.TaskID)
	if err != nil || !has {
		return nil, nil, err
	}
	return home, task, nil
}

// noteAddedPullMerged records pr, if it is an added repo's task pull request, and then its merge, as merger.
func noteAddedPullMerged(ctx context.Context, pr *issues_model.PullRequest, merger int64) error {
	if !addedReposOn() || !pr.HasMerged {
		return nil
	}
	if err := recordAddedPullOf(ctx, pr); err != nil {
		return err
	}
	rows, err := anorak_model.ListAgentTaskReposOfPull(ctx, pr.BaseRepoID, pr.Index)
	if err != nil {
		return err
	}
	for _, row := range rows {
		home, task, err := rowTask(ctx, row)
		if err != nil || task == nil {
			return err
		}
		if err := writeAddedPullMerged(ctx, home, task.Index, row, pr, merger); err != nil {
			return err
		}
	}
	return nil
}

// writeAddedPullMerged writes repo_pr.merged for pr as actorID while the row still has it and no merge recorded, with
// the task's running Merge all run when that merged it.
func writeAddedPullMerged(ctx context.Context, home *repo_model.Repository, index int64, read *anorak_model.AgentTaskRepo, pr *issues_model.PullRequest, actorID int64) error {
	_, err := appendAgentTask(ctx, home, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		row, ok, err := sameRow(ctx, task, read)
		if err != nil || !ok || row.PRIndex != pr.Index || row.MergedSHA != "" || !pr.HasMerged || pr.MergedCommitID == "" {
			return &writePlan{done: true}, err
		}
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if err != nil {
			return &writePlan{done: true}, util.Iif(repo_model.IsErrRepoNotExist(err), nil, err)
		}
		if ok, err := isBranchPull(ctx, added, row.Branch, row.BaseBranch, pr); err != nil || !ok { // retargeted, then merged
			return &writePlan{done: true}, err
		}
		if actorID <= 0 {
			actorID = task.DriverID // a merger since deleted
		}
		data, err := json.Marshal(agent.RepoPRMerged{RepoID: row.AddedRepoID, Index: pr.Index, SHA: pr.MergedCommitID, Run: mergeRunTag(task, row.AddedRepoID, pr, actorID)})
		if err != nil {
			return nil, err
		}
		return &writePlan{events: []agent.Envelope{{Kind: agent.KindRepoPRMerged, Actor: agent.Actor{Type: agent.ActorUser, UserID: actorID}, Data: data}}}, nil
	})
	return err
}

// reconcileAddedPulls records the added repos' pull requests the notifier missed: one opened, or opened and merged,
// without its event, and a recorded one merged without repo_pr.merged.
func reconcileAddedPulls(ctx context.Context) {
	if !addedReposOn() {
		return
	}
	pulls, err := anorak_model.ListUnrecordedAgentTaskRepoPulls(ctx)
	if err != nil {
		log.Error("%s added repos' pull requests: %v", logPrefix, err)
		return
	}
	for _, id := range pulls {
		pr, err := issues_model.GetPullRequestByID(ctx, id)
		if err == nil {
			err = recordAddedPullOf(ctx, pr)
		}
		if err == nil && pr.HasMerged {
			err = noteAddedPullMerged(ctx, pr, pr.MergerID)
		}
		if err != nil {
			log.Error("%s added repo pull request %d: %v", logPrefix, id, err)
		}
	}
}

// addedPullStands reports whether a current row of the task has a recorded pull request that is open or merged.
func addedPullStands(ctx context.Context, task *anorak_model.AgentTask) (bool, error) {
	if !addedReposOn() {
		return false, nil
	}
	rows, err := anorak_model.ListAgentTaskRepos(ctx, task.ID)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.Removed || row.PRIndex == 0 {
			continue
		}
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return false, err
		}
		pr, err := addedMember(ctx, added, row)
		if err == nil && pr != nil {
			err = pr.LoadIssue(ctx)
		}
		if err != nil {
			return false, err
		}
		if pr != nil && pullStands(pr) {
			return true, nil
		}
	}
	return false, nil
}

// taskRepoPulls is Open pull request's answer for each current row, as doer may see it now: a row only for a reader of
// its repo's code, its pull request only for a reader of its pull requests; reasons are this call's.
func taskRepoPulls(ctx context.Context, doer *user_model.User, home *repo_model.Repository, index int64, reasons map[int64]string) ([]TaskRepoPull, error) {
	rows, err := currentTaskRepos(ctx, home, index)
	if err != nil {
		return nil, err
	}
	var out []TaskRepoPull
	for _, row := range rows {
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, added, doer)
		if err != nil {
			return nil, err
		}
		if !perm.CanRead(unit_model.TypeCode) {
			continue
		}
		p := TaskRepoPull{Repo: added.FullName(), Reason: reasons[row.AddedRepoID]}
		if perm.CanRead(unit_model.TypePullRequests) {
			pr, err := addedMember(ctx, added, row)
			if err != nil {
				return nil, err
			}
			if pr != nil {
				p.PRIndex = pr.Index
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// withRepoReasons adds each repo's answer to a refusal of Open pull request, so a call that opened nothing says why
// for every repo the caller may see.
func withRepoReasons(ctx context.Context, doer *user_model.User, home *repo_model.Repository, index int64, err error, reasons map[int64]string) error {
	var refused *AgentError
	if !errors.As(err, &refused) || refused.Status >= http.StatusInternalServerError {
		return err
	}
	pulls, perr := taskRepoPulls(ctx, doer, home, index, reasons)
	if perr != nil {
		return perr
	}
	answer := *refused
	answer.Current = map[string]any{"repos": ToAPIRepoPulls(pulls)}
	return &answer
}

// ToAPIRepoPulls is Open pull request's repos as the API and the page answer them.
func ToAPIRepoPulls(pulls []TaskRepoPull) []*api.AgentCommandRepoPull {
	out := make([]*api.AgentCommandRepoPull, 0, len(pulls))
	for _, p := range pulls {
		out = append(out, &api.AgentCommandRepoPull{Repo: p.Repo, PRIndex: p.PRIndex, Reason: p.Reason})
	}
	return out
}

// taskRowsOf are the task's current rows, none while the switch is off.
func taskRowsOf(ctx context.Context, task *anorak_model.AgentTask) ([]*anorak_model.AgentTaskRepo, error) {
	if !addedReposOn() {
		return nil, nil
	}
	rows, err := anorak_model.ListAgentTaskRepos(ctx, task.ID)
	return slices.DeleteFunc(rows, func(r *anorak_model.AgentTaskRepo) bool { return r.Removed }), err
}

// rowMerged reports whether the row's change is in: its recorded pull request merged, or its repo gone.
func rowMerged(ctx context.Context, row *anorak_model.AgentTaskRepo) (bool, error) {
	if row.MergedSHA != "" {
		return true, nil
	}
	added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return true, nil
	} else if err != nil || row.PRIndex == 0 {
		return false, err
	}
	pr, err := issues_model.GetPullRequestByIndex(ctx, added.ID, row.PRIndex)
	if issues_model.IsErrPullRequestNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	ok, err := isBranchPull(ctx, added, row.Branch, row.BaseBranch, pr)
	return ok && pr.HasMerged, err
}

// taskReposGit is the task's added repos as doer may see them: a row only for a reader of its repo's code, its pull
// request only for a reader of its pull requests. openable is whether one has room for its pull request, settling
// whether checks are pending on one, and merged, set when the task has added repos, whether every one of them has its
// pull request merged, seen by doer or not.
func taskReposGit(ctx context.Context, doer *user_model.User, task *anorak_model.AgentTask) (out []*api.AgentGitTaskRepo, openable, settling bool, merged *bool) {
	rows, err := taskRowsOf(ctx, task)
	if err != nil {
		log.Error("AgentTaskGit: added repos of task %d: %v", task.ID, err)
		return nil, false, false, nil
	}
	if len(rows) == 0 {
		return nil, false, false, nil
	}
	all := true
	for _, row := range rows {
		if all {
			done, err := rowMerged(ctx, row)
			if err != nil {
				log.Error("AgentTaskGit: merged pull request of task %d in repo %d: %v", task.ID, row.AddedRepoID, err)
			}
			all = done
		}
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if err != nil {
			continue
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, added, doer)
		if err != nil || !perm.CanRead(unit_model.TypeCode) {
			continue
		}
		g, pending := taskRepoGit(ctx, doer, perm, task, added, row)
		out = append(out, g)
		openable = openable || g.Blocker == ""
		settling = settling || pending
	}
	return out, openable, settling, &all
}

// taskRepoGit is one added repo's row for a reader of its code, whose permission there perm is, and whether checks
// are pending on its branch.
func taskRepoGit(ctx context.Context, doer *user_model.User, perm access_model.Permission, task *anorak_model.AgentTask, added *repo_model.Repository, row *anorak_model.AgentTaskRepo) (*api.AgentGitTaskRepo, bool) {
	link := added.Link()
	base, err := currentBase(ctx, added, row.BaseBranch)
	if err != nil {
		log.Error("AgentTaskGit: base of %s: %v", added.FullName(), err)
	}
	g := &api.AgentGitTaskRepo{
		Repo: added.FullName(), RepoID: added.ID, RepoURL: link, Branch: row.Branch, Base: base, State: string(row.State),
		PublicName: row.PublicName, Position: row.Position, MorePrivate: morePrivateThan(ctx, task, added),
		URL:        link + "/src/branch/" + util.PathEscapeSegments(row.Branch),
		CompareURL: link + "/compare/" + util.PathEscapeSegments(base) + "..." + util.PathEscapeSegments(row.Branch),
	}
	var head string
	if row.Branch != "" && row.State == anorak_model.TaskRepoReady {
		head, _ = taskBranchHead(ctx, added, row.Branch)
	}
	known, pending := false, false
	if baseHead, _ := taskBranchHead(ctx, added, base); head != "" && baseHead != "" {
		if facts := loadGitFacts(ctx, added, baseHead, head, true); facts.err == nil {
			known, g.Ahead, g.Behind, g.Merge = true, facts.ahead, facts.behind, facts.merge
		}
	}
	if head != "" {
		if g.Checks, err = commitChecks(ctx, added, head); err != nil {
			log.Error("AgentTaskGit: checks of %s in %s: %v", row.Branch, added.FullName(), err)
		} else {
			pending = g.Checks.State == "pending" && perm.CanRead(unit_model.TypePullRequests)
		}
	}
	holds := false
	if perm.CanRead(unit_model.TypePullRequests) {
		if pr, err := rowPull(ctx, added, row); err != nil {
			log.Error("AgentTaskGit: pull request of %s in %s: %v", row.Branch, added.FullName(), err)
		} else if pr != nil {
			if g.Pull, err = pullOf(ctx, pr); err != nil {
				log.Error("AgentTaskGit: pull request #%d in %s: %v", pr.Index, added.FullName(), err)
			}
			holds = rowPullHolds(ctx, added, row, pr)
		}
	}
	switch {
	case row.State == anorak_model.TaskRepoCollision || row.State == anorak_model.TaskRepoMissing:
		g.Blocker = string(row.State)
	case row.State != anorak_model.TaskRepoReady:
		g.Blocker = "not_ready"
	case head == "":
		g.Blocker = "no_branch"
	case holds:
		g.Blocker = "pull_exists"
	case !known:
		g.Blocker = "unknown"
	case g.Ahead == 0:
		g.Blocker = "nothing_ahead"
	case doer == nil || doer.ID != task.DriverID:
		g.Blocker = "driver_only"
	case !perm.CanWrite(unit_model.TypePullRequests):
		g.Blocker = "no_pulls"
	}
	return g, pending
}

// PullSet is the "Part of a change" box of a task's pull request page, for one reader.
type PullSet struct {
	Pulls []*PullSetEntry
	// TaskName and TaskURL name the task, only for a reader of its repo's agents
	TaskName, TaskURL string
}

// PullSetEntry is one of the change's pull requests the reader may see.
type PullSetEntry struct {
	Repo   string
	Index  int64
	URL    string
	State  string // open, merged or closed
	Checks string // the required checks' state, empty when there are none
	This   bool
}

// TaskPullSet is the box for pr's page when pr is a current pull request of a task with added repos: the task's pull
// requests in merge order, each only for a reader of its repo's code and pull requests, nothing hinting at the others,
// and the task's link only for a reader of its repo's agents. Nil when there is nothing to show: one pull request
// alone and no link say nothing.
func TaskPullSet(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) (*PullSet, error) {
	if pr.HeadRepoID != pr.BaseRepoID || pr.Flow != issues_model.PullRequestFlowGithub {
		return nil, nil //nolint:nilnil // nil is "no box"
	}
	home, task, err := pullSetTask(ctx, pr)
	if err != nil || task == nil {
		return nil, err
	}
	rows, err := taskRowsOf(ctx, task)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	set := &PullSet{}
	add := func(repo *repo_model.Repository, member *issues_model.PullRequest) error {
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
		if err != nil || !perm.CanRead(unit_model.TypeCode) || !perm.CanRead(unit_model.TypePullRequests) {
			return err
		}
		if member.Issue == nil {
			if err := member.LoadIssue(ctx); err != nil {
				return err
			}
		}
		member.Issue.Repo, member.BaseRepo = repo, repo
		p, err := pullOf(ctx, member)
		if err != nil {
			return err
		}
		set.Pulls = append(set.Pulls, &PullSetEntry{Repo: repo.FullName(), Index: member.Index, URL: member.Issue.Link(), State: p.State, Checks: p.Checks, This: member.ID == pr.ID})
		return nil
	}
	homeAdded := false
	addHome := func() error {
		homeAdded = true
		member, err := homeMember(ctx, home, task)
		if err != nil || member == nil {
			return err
		}
		return add(home, member)
	}
	for _, row := range rows {
		if row.Position > 0 && !homeAdded {
			if err := addHome(); err != nil {
				return nil, err
			}
		}
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		member, err := addedMember(ctx, added, row)
		if err != nil {
			return nil, err
		}
		if member != nil {
			if err := add(added, member); err != nil {
				return nil, err
			}
		}
	}
	if !homeAdded {
		if err := addHome(); err != nil {
			return nil, err
		}
	}
	if perm, err := access_model.GetDoerRepoPermission(ctx, home, doer); err != nil {
		return nil, err
	} else if CanReadAgents(ctx, perm) {
		set.TaskName, set.TaskURL = fmt.Sprintf("%s #%d", home.FullName(), task.Index), fmt.Sprintf("%s/agents/%d", home.Link(), task.Index)
	}
	if len(set.Pulls) < 2 && set.TaskURL == "" {
		return nil, nil //nolint:nilnil // nil is "no box"
	}
	return set, nil
}

// pullSetTask is the task pr is a current pull request of, in its home repo or an added one, nil when none.
func pullSetTask(ctx context.Context, pr *issues_model.PullRequest) (*repo_model.Repository, *anorak_model.AgentTask, error) {
	if !addedReposOn() {
		return nil, nil, nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, pr.BaseRepoID)
	if err != nil {
		return nil, nil, err
	}
	task, has, err := db.Get[anorak_model.AgentTask](ctx, builder.Eq{"repo_id": pr.BaseRepoID, "branch": pr.HeadBranch})
	if err != nil {
		return nil, nil, err
	}
	if has {
		if member, err := homeMember(ctx, repo, task); err != nil || member != nil && member.ID == pr.ID {
			return repo, util.Iif(err == nil, task, nil), err
		}
	}
	rows, err := anorak_model.ListAgentTaskReposOfPull(ctx, pr.BaseRepoID, pr.Index)
	if err != nil {
		return nil, nil, err
	}
	for _, row := range rows {
		if ok, err := isBranchPull(ctx, repo, row.Branch, row.BaseBranch, pr); err != nil || !ok {
			if err != nil {
				return nil, nil, err
			}
			continue
		}
		return rowTask(ctx, row)
	}
	return nil, nil, nil
}

// homeMember is the task's own pull request while it is from the task's branch to its base, nil otherwise.
func homeMember(ctx context.Context, home *repo_model.Repository, task *anorak_model.AgentTask) (*issues_model.PullRequest, error) {
	pr, has, err := taskPull(ctx, home, task)
	if err != nil || !has {
		return nil, err
	}
	if ok, err := isBranchPull(ctx, home, task.Branch, task.BaseBranch, pr); err != nil || !ok {
		return nil, err
	}
	return pr, nil
}

// addedMember is the row's recorded pull request while it is from the row's branch to its base, nil otherwise.
func addedMember(ctx context.Context, added *repo_model.Repository, row *anorak_model.AgentTaskRepo) (*issues_model.PullRequest, error) {
	if row.PRIndex == 0 {
		return nil, nil //nolint:nilnil // nil is "not a member"
	}
	pr, err := issues_model.GetPullRequestByIndex(ctx, added.ID, row.PRIndex)
	if issues_model.IsErrPullRequestNotExist(err) {
		return nil, nil //nolint:nilnil // nil is "not a member"
	} else if err != nil {
		return nil, err
	}
	if ok, err := isBranchPull(ctx, added, row.Branch, row.BaseBranch, pr); err != nil || !ok {
		return nil, err
	}
	return pr, nil
}
