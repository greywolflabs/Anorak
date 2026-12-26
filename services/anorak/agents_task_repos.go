// Copyright 2026 GreyWolf Labs. All rights reserved.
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
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// TaskRepoPick is a repo a person adds to a task, by full name, with the generic name its branch and pull request take
// when it is more open than home, needed then. Expect is that name as the person was shown it (number included): a
// different one now refuses the add, so nothing public takes a name they didn't see.
type TaskRepoPick struct {
	Repo   string `json:"repo"`
	Name   string `json:"name,omitzero"`
	Expect string `json:"expect,omitzero"`
}

var errAddedReposOff = agentErr(http.StatusUnprocessableEntity, "not_available", "changing several repositories in one task is switched off on this server")

// addedReposOn reports whether tasks may change repos besides their own (docs/anorak/agents.md, "The switch").
func addedReposOn() bool { return setting.AnorakAgents.AddedRepos }

// pickedRepo resolves a full name to a repo the driver may add to the task of home; one that doesn't exist answers
// like one the driver can't read.
func pickedRepo(ctx context.Context, driver *user_model.User, home *repo_model.Repository, fullName string) (*repo_model.Repository, error) {
	owner, name, ok := strings.Cut(strings.TrimSpace(fullName), "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "repo must be owner/name")
	}
	added, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, agentErr(http.StatusNotFound, "not_found", "there is no repository %s/%s you can read", owner, name)
	} else if err != nil {
		return nil, err
	}
	if refusal, err := addedRepoRefusal(ctx, driver, home, added); err != nil || refusal != nil {
		return nil, cmp.Or[error](err, refusal)
	}
	return added, nil
}

// planAddedRepos is the repo.added of each pick for the task of home, as it is after the events before it: refused
// unless the switch is on, each repo is one the driver may add, the task doesn't change it already, and the task
// changes at most MaxAddedRepos. title is the task's as the journal keeps it, which names the branches.
func planAddedRepos(ctx context.Context, driver *user_model.User, home *repo_model.Repository, task *anorak_model.AgentTask, title string, issues []int64, picks []TaskRepoPick) ([]agent.Envelope, error) {
	if len(picks) == 0 {
		return nil, nil
	}
	if !addedReposOn() {
		return nil, errAddedReposOff
	}
	if task.NodeRunID != 0 {
		return nil, agentErr(http.StatusConflict, "pipeline_task", "a pipeline's task changes only its own repository")
	}
	if task.PullID != 0 {
		return nil, pullTaskRefusal(ctx, task)
	}
	if task.WorkspaceMode.OrDefault() == agent.WorkspaceProject {
		return nil, agentErr(http.StatusConflict, "project_mode", "added repositories need the task's own folder: start the task in its own folder")
	}
	if task.WorkspaceMode == agent.WorkspaceSameFiles {
		return nil, agentErr(http.StatusConflict, "same_files", "a same-files chat changes only its project")
	}
	rows, err := loadTaskRepos(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	current := 0
	for _, r := range rows {
		if !r.Removed {
			current++
		}
	}
	if current+len(picks) > agent.MaxAddedRepos {
		return nil, agentErr(http.StatusConflict, "too_many", "a task changes at most %d repositories besides its own", agent.MaxAddedRepos)
	}
	events := make([]agent.Envelope, 0, len(picks))
	seen := map[int64]bool{}
	for _, pick := range picks {
		added, err := pickedRepo(ctx, driver, home, pick.Repo)
		if err != nil {
			return nil, err
		}
		if old := rows[added.ID]; seen[added.ID] || old != nil && !old.Removed {
			return nil, agentErr(http.StatusConflict, "exists", "the task changes %s already", added.FullName())
		}
		seen[added.ID] = true
		batch, err := planAddedRepo(ctx, home, task, title, issues, added, pick, rows[added.ID])
		if err != nil {
			return nil, err
		}
		events = append(events, batch...)
	}
	return events, nil
}

// planAddedRepo is one repo's repo.added, its branch named when the task has its own. A repo removed while ready whose
// branch is still at the task's last checkpoint there takes that branch back, which is the task's already.
func planAddedRepo(ctx context.Context, home *repo_model.Repository, task *anorak_model.AgentTask, title string, issues []int64, added *repo_model.Repository, pick TaskRepoPick, old *anorak_model.AgentTaskRepo) ([]agent.Envelope, error) {
	gitRepo, err := git.OpenRepository(ctx, added)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	base, err := gitRepo.GetBranchCommitID(ctx, added.DefaultBranch)
	if err != nil {
		return nil, agentErr(http.StatusConflict, "no_base", "%s has no default branch yet", added.FullName())
	}
	d := agent.RepoAdded{
		RepoID: added.ID, FullName: added.FullName(), Folder: agent.AddedRepoFolder(added.FullName()), BaseBranch: added.DefaultBranch,
		BaseSHA: base, AddedBy: agent.AddedByPerson,
	}
	_, open := comparePrivacy(ctx, home, added)
	public := open != SureNo // unsure counts as more open, so nothing of home reaches it
	system := agent.Actor{Type: agent.ActorSystem}
	var after []agent.Envelope
	if task.Branch != "" && old != nil && old.State == anorak_model.TaskRepoReady && (old.PublicName != "") == public {
		head, err := taskBranchHead(ctx, added, old.Branch)
		if err != nil {
			return nil, err
		}
		if old.CheckpointSHA != "" && head == old.CheckpointSHA { // a base commit alone says nothing of who made it
			d.Branch, d.BranchSHA, d.PublicName = old.Branch, head, old.PublicName
			creating, _ := json.Marshal(agent.RepoBranchCreating{RepoID: added.ID, Started: agentNow().UTC()})
			made, _ := json.Marshal(agent.RepoBranchMade{RepoID: added.ID, SHA: head})
			after = []agent.Envelope{{Kind: agent.KindRepoBranchCreating, Actor: system, Data: creating}, {Kind: agent.KindRepoBranchMade, Actor: system, Data: made}}
		}
	}
	if d.Branch == "" {
		if public {
			if strings.TrimSpace(pick.Name) == "" { // shown before anything of it is public (docs/anorak/agents.md, "Branches")
				return nil, agentErr(http.StatusUnprocessableEntity, "name_needed", "people who can't read %s can read %s: give the name its branch and pull request take there, such as %q", home.FullName(), added.FullName(), title)
			}
			if d.PublicName, err = publicRepoName(ctx, gitRepo, added, task, issues, pick.Name); err != nil {
				return nil, err
			}
		}
		if task.Branch != "" {
			if d.Branch, err = freeRepoBranch(ctx, gitRepo, added, task.ID, repoBranchBase(home, task, title, d.PublicName)); err != nil {
				return nil, err
			}
			d.BranchSHA = base
		}
	}
	if pick.Expect != "" && pick.Expect != d.PublicName {
		e := agentErr(http.StatusConflict, "name_changed", "in %s the branch and pull request would now be called %q, not %q: check it and send again", added.FullName(), d.PublicName, pick.Expect)
		e.Current = map[string]any{"repo": added.FullName(), "public_name": d.PublicName}
		return nil, e
	}
	data, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	return append([]agent.Envelope{{Kind: agent.KindRepoAdded, Actor: agent.Actor{Type: agent.ActorUser, UserID: task.DriverID}, Data: data}}, after...), nil
}

// repoBranchBase is the name an added repo's branch starts from: home's task branch under home's name, or, in a repo
// more open than home, the generic name alone, which says nothing of home.
func repoBranchBase(home *repo_model.Repository, task *anorak_model.AgentTask, title, publicName string) string {
	if publicName != "" {
		return "task/" + publicName
	}
	return ciBranchName(home, agent.TaskBranch(task.Index, title))
}

// publicRepoName is the generic name of a repo more open than home: the task's first linked issue's number, else the
// task's own, and the generic name asked, the first whose branch is free.
func publicRepoName(ctx context.Context, gitRepo *git.Repository, added *repo_model.Repository, task *anorak_model.AgentTask, issues []int64, name string) (string, error) {
	id := task.Index
	if len(issues) > 0 {
		issue, err := issues_model.GetIssueByID(ctx, issues[0])
		if err != nil {
			return "", err
		}
		id = issue.Index
	}
	public := strconv.FormatInt(id, 10)
	if slug := agent.Slug(name); slug != "" {
		public += "-" + slug
	}
	branch, err := freeRepoBranch(ctx, gitRepo, added, task.ID, "task/"+public)
	return strings.TrimPrefix(branch, "task/"), err
}

// maxBranchTries bounds the search for a free name.
const maxBranchTries = 100

// freeRepoBranch is the first of name, name-2, … that is no branch of added and no other task's current row's there:
// a row's name is reserved before its branch exists.
func freeRepoBranch(ctx context.Context, gitRepo *git.Repository, added *repo_model.Repository, taskID int64, name string) (string, error) {
	for i := 1; i <= maxBranchTries; i++ {
		try := name
		if i > 1 {
			try += "-" + strconv.Itoa(i)
		}
		if !git.IsValidRefPattern(try) || gitRepo.IsBranchExist(ctx, try) {
			continue
		}
		rows, err := anorak_model.ListAgentTaskReposOfBranch(ctx, added.ID, try)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(rows, func(r *anorak_model.AgentTaskRepo) bool { return r.TaskID != taskID }) {
			return try, nil
		}
	}
	return "", agentErr(http.StatusConflict, "collision", "%s has no free branch name like %s", added.FullName(), name)
}

// planRepoBranches names the branch of every current added repo without one, at the event that sets home's, from the
// head of its base branch now.
func planRepoBranches(ctx context.Context, home *repo_model.Repository, task *anorak_model.AgentTask) (map[int64]agent.RepoBranch, error) {
	if task.ID == 0 {
		return nil, nil //nolint:nilnil // a task not created yet names no branches
	}
	rows, err := anorak_model.ListAgentTaskRepos(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	var out map[int64]agent.RepoBranch
	for _, row := range rows {
		if row.Removed || row.Branch != "" {
			continue
		}
		if !addedReposOn() {
			return nil, errAddedReposOff
		}
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if repo_model.IsErrRepoNotExist(err) {
			return nil, agentErr(http.StatusConflict, "no_base", "%s is gone: remove it from the task first", row.FullNameAtAdd)
		} else if err != nil {
			return nil, err
		}
		b, err := nameRepoBranch(ctx, home, task, added, row)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = map[int64]agent.RepoBranch{}
		}
		out[row.AddedRepoID] = b
	}
	return out, nil
}

func nameRepoBranch(ctx context.Context, home *repo_model.Repository, task *anorak_model.AgentTask, added *repo_model.Repository, row *anorak_model.AgentTaskRepo) (agent.RepoBranch, error) {
	gitRepo, err := git.OpenRepository(ctx, added)
	if err != nil {
		return agent.RepoBranch{}, err
	}
	defer gitRepo.Close()
	sha, err := gitRepo.GetBranchCommitID(ctx, row.BaseBranch)
	if err != nil {
		return agent.RepoBranch{}, agentErr(http.StatusConflict, "no_base", "%s's base branch %s is gone: remove %s from the task and add it again", added.FullName(), row.BaseBranch, added.FullName())
	}
	branch, err := freeRepoBranch(ctx, gitRepo, added, task.ID, repoBranchBase(home, task, task.Title, row.PublicName))
	return agent.RepoBranch{Branch: branch, BranchSHA: sha}, err
}

// planRemoveRepo is the repo.removed of the task's current row for a repo named by its full name, now or when added,
// refused while it has a pull request from the task that is open or merged.
func planRemoveRepo(ctx context.Context, task *anorak_model.AgentTask, fullName string) (*agent.Envelope, error) {
	if !addedReposOn() {
		return nil, errAddedReposOff
	}
	row, err := taskRepoNamed(ctx, task, fullName)
	if err != nil {
		return nil, err
	}
	if added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID); err == nil {
		pr, err := addedMember(ctx, added, row) // one retargeted is no longer the task's
		if err == nil && pr != nil {
			err = pr.LoadIssue(ctx)
		}
		if err != nil {
			return nil, err
		}
		if pr != nil && (pr.HasMerged || !pr.Issue.IsClosed) {
			return nil, agentErr(http.StatusConflict, "has_pull", "%s has a pull request from the task: close it unmerged first", row.FullNameAtAdd)
		}
	} else if !repo_model.IsErrRepoNotExist(err) {
		return nil, err
	}
	if row.Branch != "" { // one opened by hand whose record hasn't come yet, to any base
		open, err := db.GetEngine(ctx).Table("pull_request").Join("INNER", "issue", "issue.id = pull_request.issue_id").
			Where(builder.Eq{"pull_request.head_repo_id": row.AddedRepoID, "pull_request.base_repo_id": row.AddedRepoID, "pull_request.head_branch": row.Branch, "issue.is_closed": false}).
			Exist()
		if err != nil {
			return nil, err
		}
		if open {
			return nil, agentErr(http.StatusConflict, "has_pull", "%s has a pull request from the task: close it unmerged first", row.FullNameAtAdd)
		}
	}
	data, err := json.Marshal(agent.RepoRemoved{RepoID: row.AddedRepoID})
	return &agent.Envelope{Kind: agent.KindRepoRemoved, Data: data}, err
}

// taskRepoNamed is the task's current row for a repo by its full name now, or as added when it was renamed or deleted.
func taskRepoNamed(ctx context.Context, task *anorak_model.AgentTask, fullName string) (*anorak_model.AgentTaskRepo, error) {
	rows, err := anorak_model.ListAgentTaskRepos(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(fullName, "/")
	if added, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name); err == nil {
		if i := slices.IndexFunc(rows, func(r *anorak_model.AgentTaskRepo) bool { return !r.Removed && r.AddedRepoID == added.ID }); i >= 0 {
			return rows[i], nil
		}
	} else if !repo_model.IsErrRepoNotExist(err) {
		return nil, err
	}
	if i := slices.IndexFunc(rows, func(r *anorak_model.AgentTaskRepo) bool {
		return !r.Removed && strings.EqualFold(r.FullNameAtAdd, fullName)
	}); i >= 0 {
		return rows[i], nil
	}
	return nil, agentErr(http.StatusNotFound, "not_found", "the task doesn't change %s", fullName)
}

// taskRepoLockKey is held while one added repo of one task is added, removed, or its branch made, restored or checked,
// outside every repo lock: the journal writes take home's agent lock and the push the added repo's, one after the
// other, never both.
func taskRepoLockKey(homeID, index, addedRepoID int64) string {
	return fmt.Sprintf("anorak_task_repo_%d_%d_%d", homeID, index, addedRepoID)
}

// repoBranchNamesLockKey is held while a branch name in an added repo is chosen and written to a task's journal, so
// two tasks never take the same free name. It is no repo lock: taken after a task's lifecycle lock, before home's.
func repoBranchNamesLockKey(addedRepoID int64) string {
	return fmt.Sprintf("anorak_repo_branch_names_%d", addedRepoID)
}

// commandRepoLocks are the locks a command takes before home's, in this order: an add or remove's taskRepoLockKey,
// then the repoBranchNamesLockKey of every added repo it may name a branch in, by repo ID. A repo it can't resolve
// gets none, and its plan refuses it.
func commandRepoLocks(ctx context.Context, home *repo_model.Repository, index int64, cmd AgentCommand) ([]string, error) {
	if !addedReposOn() {
		return nil, nil
	}
	var keys []string
	var naming []int64
	for _, pick := range cmd.Repos {
		owner, name, _ := strings.Cut(strings.TrimSpace(pick.Repo), "/")
		added, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		if cmd.Op == OpAddRepo && len(cmd.Repos) == 1 {
			keys = append(keys, taskRepoLockKey(home.ID, index, added.ID))
		}
		naming = append(naming, added.ID)
	}
	if index != 0 {
		task, has, err := anorak_model.GetAgentTask(ctx, home.ID, index)
		if err != nil {
			return nil, err
		}
		if has {
			rows, err := anorak_model.ListAgentTaskRepos(ctx, task.ID)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if !row.Removed && row.Branch == "" { // named with home's branch
					naming = append(naming, row.AddedRepoID)
				}
			}
			if cmd.Op == OpRemoveRepo {
				row, err := taskRepoNamed(ctx, task, cmd.Repo)
				if _, refused := errors.AsType[*AgentError](err); !refused && err != nil {
					return nil, err
				} else if err == nil {
					keys = append(keys, taskRepoLockKey(home.ID, index, row.AddedRepoID))
				}
			}
		}
	}
	slices.Sort(naming)
	for _, id := range slices.Compact(naming) {
		keys = append(keys, repoBranchNamesLockKey(id))
	}
	return keys, nil
}

// lockAll takes keys in order; the func it answers lets them all go.
func lockAll(ctx context.Context, keys []string) (func(), error) {
	releases := make([]func(), 0, len(keys))
	release := func() {
		for _, r := range slices.Backward(releases) {
			r()
		}
	}
	for _, key := range keys {
		r, err := globallock.Lock(ctx, key)
		if err != nil {
			release()
			return nil, err
		}
		releases = append(releases, r)
	}
	return release, nil
}

// ensureTaskRepoBranches makes the named branches of the task's added repos that aren't made yet, and marks those
// taken by someone else or deleted, one row at a time, holding no lock between them.
func ensureTaskRepoBranches(ctx context.Context, home *repo_model.Repository, index int64) error {
	if !addedReposOn() {
		return nil
	}
	task, err := catchUpTaskOf(ctx, home, index)
	if err != nil || task == nil {
		return err
	}
	rows, err := anorak_model.ListAgentTaskRepos(ctx, task.ID)
	if err != nil {
		return err
	}
	var errs []error
	for _, row := range rows {
		if !row.Removed && row.Branch != "" {
			errs = append(errs, ensureTaskRepoBranch(ctx, home, index, task.ID, row.AddedRepoID, false))
		}
	}
	return errors.Join(errs...)
}

var errNoCheckpoint = agentErr(http.StatusConflict, "no_checkpoint", "the task has no commit of that branch to restore it at: remove the repository from the task and add it again")

// RestoreTaskRepo recreates a deleted added repo's branch at its last checkpoint, for the task's driver.
func RestoreTaskRepo(ctx context.Context, doer *user_model.User, perm access_model.Permission, home *repo_model.Repository, index int64, fullName string) error {
	if !addedReposOn() {
		return errAddedReposOff
	}
	task, err := catchUpTaskOf(ctx, home, index)
	if err != nil {
		return err
	}
	if task == nil {
		return errAgentsNotFound
	}
	if ok, err := CanRunAgents(ctx, doer, perm, home); err != nil || !ok || task.DriverID != doer.ID {
		return cmp.Or[error](err, agentErr(http.StatusForbidden, "forbidden", "not allowed on this task"))
	}
	row, err := taskRepoNamed(ctx, task, fullName)
	if err != nil {
		return err
	}
	if row.State != anorak_model.TaskRepoMissing {
		return agentErr(http.StatusConflict, "not_missing", "%s's task branch isn't deleted", row.FullNameAtAdd)
	}
	return ensureTaskRepoBranch(ctx, home, index, task.ID, row.AddedRepoID, true)
}

// ensureTaskRepoBranch makes, recovers or marks one row's branch (docs/anorak/agents.md, "Branches"). Only restore
// recreates a missing one, at the row's last checkpoint.
func ensureTaskRepoBranch(ctx context.Context, home *repo_model.Repository, index, taskID, addedRepoID int64, restore bool) error {
	return globallock.LockAndDo(ctx, taskRepoLockKey(home.ID, index, addedRepoID), func(ctx context.Context) error {
		if !addedReposOn() {
			return errAddedReposOff
		}
		task, err := catchUpTaskOf(ctx, home, index)
		if err != nil || task == nil || task.ID != taskID {
			return err
		}
		row, has, err := anorak_model.GetAgentTaskRepo(ctx, taskID, addedRepoID)
		if err != nil || !has || row.Removed || row.Branch == "" {
			return err
		}
		added, err := repo_model.GetRepositoryByID(ctx, addedRepoID)
		if repo_model.IsErrRepoNotExist(err) {
			return nil // gone, and its branch with it
		} else if err != nil {
			return err
		}
		want := cmp.Or(row.CheckpointSHA, row.BranchSHA)
		head, err := taskBranchHead(ctx, added, row.Branch)
		if err != nil {
			return err
		}
		mark := func(state anorak_model.TaskRepoState) error {
			_, err := anorak_model.SetAgentTaskRepoState(ctx, row.ID, row.State, state)
			return err
		}
		switch row.State {
		case anorak_model.TaskRepoCollision:
			return nil
		case anorak_model.TaskRepoMissing:
			if !restore {
				return nil
			}
			if row.CheckpointSHA == "" || !commitExists(ctx, added, row.CheckpointSHA) {
				return errNoCheckpoint
			}
			if head != "" {
				return agentErr(http.StatusConflict, "collision", "%s has a branch %s again: remove the repository from the task and add it again", added.FullName(), row.Branch)
			}
		case anorak_model.TaskRepoReady:
			switch {
			case head == "" && row.Used:
				return mark(anorak_model.TaskRepoMissing) // never made again at an older commit
			case head != "" && !row.Used && head != want:
				return mark(anorak_model.TaskRepoCollision)
			case head != "":
				return nil
			}
		case anorak_model.TaskRepoReserved:
			if head != "" { // there before the task began making it: never ours
				return mark(anorak_model.TaskRepoCollision)
			}
		case anorak_model.TaskRepoCreating:
			if head != "" {
				return recoverCreatingRepo(ctx, home, index, task, row, added, head, want, mark)
			}
		}
		_, driver, err := user_model.GetPossibleUserByID(ctx, task.DriverID) // a ghost, once gone, may add nothing
		if err != nil {
			return err
		}
		refusal, err := addedRepoRefusal(ctx, driver, home, added) // the rules of adding, again before every push
		if err != nil {
			return err
		}
		if refusal == nil && row.Branch == added.DefaultBranch {
			refusal = agentErr(http.StatusConflict, "collision", "%s is %s's default branch", row.Branch, added.FullName())
		}
		if refusal != nil {
			if restore {
				return refusal
			}
			return nil // dispatch names why
		}
		if row.State != anorak_model.TaskRepoCreating { // a retry keeps the first start, which attributes the branch
			started := agentNow().UTC()
			if err := writeRepoRowEvent(ctx, home, index, row, agent.KindRepoBranchCreating, agent.RepoBranchCreating{RepoID: addedRepoID, Started: started}); err != nil {
				return err
			}
			row.State, row.CreateStartedUnix = anorak_model.TaskRepoCreating, started.Unix()
		}
		err = globallock.LockAndDo(ctx, anorak_model.AgentRepoLockKey(added.ID), func(ctx context.Context) error { // the added repo's alone
			return pushRepoBranch(ctx, added, driver, want, row.Branch)
		})
		if git.IsErrPushRejected(err) || git.IsErrPushOutOfDate(err) {
			if head, err = taskBranchHead(ctx, added, row.Branch); err != nil || head == "" {
				return cmp.Or(err, fmt.Errorf("push of %s to %s refused", row.Branch, added.FullName()))
			}
			return recoverCreatingRepo(ctx, home, index, task, row, added, head, want, mark)
		}
		if err != nil {
			return err
		}
		return writeRepoRowEvent(ctx, home, index, row, agent.KindRepoBranchMade, agent.RepoBranchMade{RepoID: addedRepoID, SHA: want})
	})
}

// unrecordedBranchWait is how long a branch made during a creation may go without its record before it counts as
// someone else's: post-receive writes the record before the push returns.
const unrecordedBranchWait = 10 * time.Minute

// recoverCreatingRepo takes a creating row's existing branch as the task's only when it is at the commit asked and its
// record says the driver pushed it after the creation began; any other is someone else's. A branch whose record isn't
// written yet is looked at again by the next pass, until unrecordedBranchWait.
func recoverCreatingRepo(ctx context.Context, home *repo_model.Repository, index int64, task *anorak_model.AgentTask, row *anorak_model.AgentTaskRepo, added *repo_model.Repository, head, want string, mark func(anorak_model.TaskRepoState) error) error {
	if head != want {
		return mark(anorak_model.TaskRepoCollision)
	}
	branch, err := git_model.GetBranchExisting(ctx, added.ID, row.Branch)
	if git_model.IsErrBranchNotExist(err) {
		if agentNow().Sub(time.Unix(row.CreateStartedUnix, 0)) > unrecordedBranchWait {
			return mark(anorak_model.TaskRepoCollision)
		}
		return nil
	} else if err != nil {
		return err
	}
	if branch.PusherID != task.DriverID || branch.UpdatedUnix < timeutil.TimeStamp(row.CreateStartedUnix) {
		return mark(anorak_model.TaskRepoCollision)
	}
	return writeRepoRowEvent(ctx, home, index, row, agent.KindRepoBranchMade, agent.RepoBranchMade{RepoID: row.AddedRepoID, SHA: head})
}

// writeRepoRowEvent writes a system event about one row, unless the row was removed or re-added since it was read.
func writeRepoRowEvent(ctx context.Context, home *repo_model.Repository, index int64, read *anorak_model.AgentTaskRepo, kind agent.Kind, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = appendAgentTask(ctx, home, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil || task.ID != read.TaskID {
			return &writePlan{done: true}, nil
		}
		row, has, err := anorak_model.GetAgentTaskRepo(ctx, read.TaskID, read.AddedRepoID)
		if err != nil {
			return nil, err
		}
		if !has || row.Removed || row.Branch != read.Branch || kind == agent.KindRepoBranchMade && row.State != anorak_model.TaskRepoCreating {
			return &writePlan{done: true}, nil
		}
		return &writePlan{events: []agent.Envelope{{Kind: kind, Actor: agent.Actor{Type: agent.ActorSystem}, Data: b}}}, nil
	})
	return err
}

// pushRepoBranch makes branch at sha in repo as driver, through the hooks, only while it is absent. Unit tests, which
// have no server for the hooks, stand in for it.
var pushRepoBranch = func(ctx context.Context, repo *repo_model.Repository, driver *user_model.User, sha, branch string) error {
	return git.PushManaged(ctx, repo, repo, git.PushOptions{
		Branch:         sha + ":" + git.BranchPrefix + branch,
		ForceWithLease: git.BranchPrefix + branch + ":", // only if the branch is still absent
		Env:            repo_module.PushingEnvironment(driver, repo),
	})
}

func commitExists(ctx context.Context, repo *repo_model.Repository, sha string) bool {
	_, _, err := gitcmd.NewCommand("cat-file", "-e").AddDynamicArguments(sha + "^{commit}").WithRepo(repo).RunStdString(ctx)
	return err == nil
}

// Why a queued task with added repos can't start, as Paused* codes, with the repo they name.
const (
	PausedAddedReposOff      = "added_repos_off"      // the switch is off
	PausedAddedReposHost     = "added_repos_host"     // the host doesn't work in added repos
	PausedAddedRepoPending   = "added_repo_pending"   // a branch isn't made yet
	PausedAddedRepoCollision = "added_repo_collision" // a branch of its name is someone else's
	PausedAddedRepoMissing   = "added_repo_missing"   // its branch was deleted
	PausedAddedRepoGone      = "added_repo_gone"      // the repo was deleted
	PausedAddedRepoRefused   = "added_repo_refused"   // the driver may no longer have the task change it
)

// PausedReason is why a queued task can't start: a Paused* code, and the added repo an added_repo_* one names.
type PausedReason struct {
	Code string
	Repo string
}

// RepoBlocker is why a task's added repos keep its turn from a host, and the repo it is about.
type RepoBlocker struct {
	Code string
	Repo string // the added repo's full name, empty for the task as a whole
}

// taskReposBlocker is why the task's added repos keep its turn from host (nil: any host), nil when nothing does:
// checked when a host is picked and when a lease is issued.
func taskReposBlocker(ctx context.Context, home *repo_model.Repository, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, host *anorak_model.AgentRunner) (*RepoBlocker, error) {
	rows, err := anorak_model.ListAgentTaskRepos(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	rows = slices.DeleteFunc(rows, func(r *anorak_model.AgentTaskRepo) bool { return r.Removed })
	switch {
	case len(rows) == 0:
		return nil, nil //nolint:nilnil // nil is "nothing blocks it"
	case !addedReposOn():
		return &RepoBlocker{Code: PausedAddedReposOff}, nil
	case host != nil && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionAddedRepos):
		return &RepoBlocker{Code: PausedAddedReposHost}, nil
	}
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		blocked := func(code string) (*RepoBlocker, error) { return &RepoBlocker{Code: code, Repo: row.FullNameAtAdd}, nil }
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if repo_model.IsErrRepoNotExist(err) {
			return blocked(PausedAddedRepoGone)
		} else if err != nil {
			return nil, err
		}
		switch row.State {
		case anorak_model.TaskRepoCollision:
			return blocked(PausedAddedRepoCollision)
		case anorak_model.TaskRepoMissing:
			return blocked(PausedAddedRepoMissing)
		}
		if refusal, err := addedRepoRefusal(ctx, driver, home, added); err != nil || refusal != nil {
			if err != nil {
				return nil, err
			}
			return blocked(PausedAddedRepoRefused)
		}
		if turn != nil && turn.Mode == agent.PhaseBuild && row.State != anorak_model.TaskRepoReady {
			return blocked(PausedAddedRepoPending)
		}
	}
	return nil, nil //nolint:nilnil // nil is "nothing blocks it"
}

// taskReposGrant is checkTaskReposGrant, and grantRepos attemptRepos; a test whose added repos are names alone stands in
// for them.
var (
	taskReposGrant = checkTaskReposGrant
	grantRepos     = attemptRepos
)

// checkTaskReposGrant refuses a lease of a task whose added repos keep it from the runner, under home's lock as the
// grant is written, so every lease issue, retries included, meets the same gate.
func checkTaskReposGrant(ctx context.Context, home *repo_model.Repository, task *anorak_model.AgentTask, runnerID int64) error {
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, runnerID)
	if err != nil || !has {
		return cmp.Or[error](err, errFenced)
	}
	turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
	if err != nil {
		return err
	}
	if !has {
		turn = nil
	}
	b, err := taskReposBlocker(ctx, home, task, turn, host)
	if err != nil || b == nil {
		return err
	}
	return agentErr(http.StatusConflict, "added_repos", "the task's added repositories keep it from this host (%s %s)", b.Code, b.Repo)
}

// attemptRepos are the task's added repos as an attempt of turn starts them (docs/anorak/agents.md, "Leases and agent
// hosts"), and the repo.used of each a build attempt uses first, written with the grant. A build attempt starts each
// from its branch's head, which before the repo's first build attempt must still be where the task made it; planning
// starts from the branch once it is there, else from the base branch. A branch that isn't there, or another's, refuses
// the grant: reconciliation marks the row, which then holds the task. Review and node turns work in home alone.
func attemptRepos(ctx context.Context, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn) ([]agent.AttemptRepo, []agent.Envelope, error) {
	if turn == nil || turn.Mode != agent.PhaseBuild && turn.Mode != agent.PhasePlan {
		return nil, nil, nil
	}
	rows, err := anorak_model.ListAgentTaskRepos(ctx, task.ID)
	if err != nil {
		return nil, nil, err
	}
	var repos []agent.AttemptRepo
	var used []agent.Envelope
	for _, row := range rows {
		if row.Removed {
			continue
		}
		added, err := repo_model.GetRepositoryByID(ctx, row.AddedRepoID)
		if err != nil {
			return nil, nil, err // a deleted repo already holds the task
		}
		refused := func(code string) error {
			return agentErr(http.StatusConflict, "added_repos", "the task's added repositories keep it from this host (%s %s)", code, row.FullNameAtAdd)
		}
		var head string
		if turn.Mode == agent.PhaseBuild {
			if head, err = taskBranchHead(ctx, added, row.Branch); err != nil {
				return nil, nil, err
			}
			made := cmp.Or(row.CheckpointSHA, row.BranchSHA)
			switch {
			case row.Branch == "" || head == "":
				return nil, nil, refused(PausedAddedRepoMissing)
			case !row.Used && head != made:
				return nil, nil, refused(PausedAddedRepoCollision)
			case !row.Used:
				data, _ := json.Marshal(agent.RepoUsed{RepoID: row.AddedRepoID, BaseSHA: head})
				used = append(used, agent.Envelope{Kind: agent.KindRepoUsed, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data})
			}
		} else {
			for _, branch := range []string{row.Branch, row.BaseBranch} {
				if branch == "" || head != "" {
					continue
				}
				if head, err = taskBranchHead(ctx, added, branch); err != nil {
					return nil, nil, err
				}
			}
			if head == "" {
				return nil, nil, refused(PausedAddedRepoMissing)
			}
		}
		repos = append(repos, agent.AttemptRepo{RepoID: row.AddedRepoID, Folder: row.Folder, BaseBranch: row.BaseBranch, Branch: row.Branch, BaseSHA: head, AddedSeq: row.AddedSeq})
	}
	return repos, used, nil
}

// leaseRepos are an attempt's added repos as its lease names them, each under its name now, so a rename follows; one
// deleted since is left out, as the task is held for it.
func leaseRepos(ctx context.Context, repos []agent.AttemptRepo) ([]agent.LeaseAddedRepo, error) {
	out := make([]agent.LeaseAddedRepo, 0, len(repos))
	for _, r := range repos {
		added, err := repo_model.GetRepositoryByID(ctx, r.RepoID)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		out = append(out, agent.LeaseAddedRepo{
			ID: added.ID, Owner: added.OwnerName, Name: added.Name, CloneURL: repo_model.ComposeHTTPSCloneURL(ctx, added.OwnerName, added.Name),
			Folder: r.Folder, BaseBranch: r.BaseBranch, Branch: r.Branch, BaseSHA: r.BaseSHA, AddedSeq: r.AddedSeq,
		})
	}
	return out, nil
}
