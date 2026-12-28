// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/util"
	"gitea.dev/services/audit"
	repo_service "gitea.dev/services/repository"

	"xorm.io/builder"
)

var (
	errAgentsActive = agentErr(http.StatusConflict, "active", "stop the task first")
	errAgentsHeld   = agentErr(http.StatusConflict, "held", "the agent host still holds the task; it lets go within a minute")
	errJournalMoved = errors.New("the task's journal moved")
)

func canDeleteAgentTask(doer *user_model.User, perm access_model.Permission, task *anorak_model.AgentTask) bool {
	return doer != nil && (perm.IsAdmin() || task.DriverID == doer.ID && perm.CanWrite(unit_model.TypeCode))
}

// agentTaskIdle is whether nothing runs the task, given its lease or nil. A damaged task takes no write that would
// stop it, so only a lease that hasn't expired yet holds it.
func agentTaskIdle(task *anorak_model.AgentTask, lease *anorak_model.AgentLease) bool {
	held := lease != nil && lease.State != anorak_model.LeaseEnded
	if task.Damaged {
		return !held || lease.ExpiresAt <= time.Now().UnixMilli()
	}
	return !held && !task.Status.IsActive() && task.PendingStop == ""
}

// AgentTasksDeletable is which of the repo's tasks, by index, the doer may delete now.
func AgentTasksDeletable(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, tasks []*anorak_model.AgentTask) (map[int64]bool, error) {
	deletable := map[int64]bool{}
	if repo.IsArchived {
		return deletable, nil
	}
	var ids []int64
	var nodeTasks []*anorak_model.AgentTask
	for _, t := range tasks {
		if canDeleteAgentTask(doer, perm, t) {
			ids = append(ids, t.ID)
			if t.NodeRunID != 0 {
				nodeTasks = append(nodeTasks, t)
			}
		}
	}
	if len(ids) == 0 {
		return deletable, nil
	}
	var leases []*anorak_model.AgentLease
	if err := db.GetEngine(ctx).In("task_id", ids).Find(&leases); err != nil {
		return nil, err
	}
	leaseOf := make(map[int64]*anorak_model.AgentLease, len(leases))
	for _, l := range leases {
		leaseOf[l.TaskID] = l
	}
	var indexes, busy []int64
	for _, t := range tasks {
		indexes = append(indexes, t.Index)
	}
	// a command still running refuses the delete, as DeleteAgentTask does
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentReceipt)).Where("repo_id = ? AND state = ?", repo.ID, anorak_model.ReceiptRunning).
		In("task_index", indexes).Cols("task_index").Find(&busy); err != nil {
		return nil, err
	}
	nodeEnded, err := nodeTasksEnded(ctx, repo.ID, nodeTasks)
	if err != nil {
		return nil, err
	}
	for _, t := range tasks {
		deletable[t.Index] = canDeleteAgentTask(doer, perm, t) && agentTaskIdle(t, leaseOf[t.ID]) && !slices.Contains(busy, t.Index) &&
			(t.NodeRunID == 0 || nodeEnded[t.Index] && !TaskHidden(perm, t))
	}
	return deletable, nil
}

// AgentTaskDeleteSoon is whether the doer may delete the damaged task once its host lets go, within the lease's TTL,
// which writes no event, so its page reads the state again.
func AgentTaskDeleteSoon(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) (bool, error) {
	if !task.Damaged || repo.IsArchived || !canDeleteAgentTask(doer, perm, task) {
		return false, nil
	}
	lease, has, err := anorak_model.GetAgentLease(ctx, task.ID)
	if err != nil || !has {
		return false, err
	}
	return !agentTaskIdle(task, lease), nil
}

// DeleteAgentTask removes a task that runs nothing: its journal, its rows, its artifacts and the attachments only its
// messages hold, and its branch when withBranch asks and the doer may delete it. Its pull request, saved work, memory
// and receipts stay.
func DeleteAgentTask(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, index int64, withBranch bool) error {
	if doer == nil {
		return agentErr(http.StatusForbidden, "forbidden", "sign in first")
	}
	if !CanReadAgents(ctx, perm) {
		return errAgentsNotFound
	}
	release, err := globallock.Lock(ctx, anorak_model.AgentRepoLockKey(repo.ID))
	if err != nil {
		return err
	}
	branch, task, err := deleteAgentTaskLocked(ctx, doer, perm, repo, index, withBranch)
	if errors.Is(err, errJournalMoved) { // once more as it is now, which may be running again
		branch, task, err = deleteAgentTaskLocked(ctx, doer, perm, repo, index, withBranch)
	}
	release() // the branch's deletion runs the push hooks, which may take the lock
	if errors.Is(err, errJournalMoved) {
		return errAgentsBusy
	}
	if err == nil && branch != "" {
		deleteTaskBranch(ctx, doer, repo, branch)
	}
	if err == nil {
		deleteTaskCIBranches(ctx, doer, task, withBranch)
		if derr := anorak_model.DeleteAgentPermissionAsks(ctx, task.ID); derr != nil {
			log.Error("deleting the permission asks of task %d: %v", task.ID, derr)
		}
		if derr := anorak_model.DeleteChatMCPCalls(ctx, task.ID); derr != nil {
			log.Error("deleting the MCP calls of task %d: %v", task.ID, derr)
		}
		if task.PullID != 0 {
			if derr := pullTaskDeleted(ctx, task); derr != nil { // the next task's create finds its key's task gone
				log.Error("telling pull request %d its task %d was deleted: %v", task.PullID, task.Index, derr)
			}
		}
		if task.FixCommentID != 0 { // after the journal went, so a failed delete leaves it working; the pass heals a crash and settles a recorded landing
			if derr := anorak_model.StopPullFix(ctx, repo.ID, task.FixCommentID, task.Index); derr != nil {
				log.Error("stopping the fix of comment %d after its task %d was deleted: %v", task.FixCommentID, task.Index, derr)
			}
		}
	}
	return err
}

// deleteAgentTaskLocked is DeleteAgentTask under the repo's agent lock, answering the branch to delete after it and the
// task.
func deleteAgentTaskLocked(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, index int64, withBranch bool) (string, *anorak_model.AgentTask, error) {
	fresh, err := repo_model.GetRepositoryByID(ctx, repo.ID)
	if err != nil {
		return "", nil, err
	}
	*repo = *fresh
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return "", nil, err
	}
	task, head, err := catchUpTask(ctx, repo, j, index)
	if err != nil {
		return "", nil, err
	}
	if task == nil {
		return "", nil, errAgentsNotFound
	}
	if TaskHidden(perm, task) {
		return "", nil, errAgentsNotFound
	}
	if ended, err := NodeTaskEnded(ctx, task); err != nil {
		return "", nil, err
	} else if !ended {
		return "", nil, pipelineTaskRefusal(task)
	}
	if !canDeleteAgentTask(doer, perm, task) {
		return "", nil, agentErr(http.StatusForbidden, "forbidden", "not allowed on this task")
	}
	if repo.IsArchived {
		return "", nil, agentErr(http.StatusForbidden, "not_eligible", "the repository is archived")
	}
	lease, has, err := anorak_model.GetAgentLease(ctx, task.ID)
	if err != nil {
		return "", nil, err
	}
	if !has {
		lease = nil
	}
	if !agentTaskIdle(task, lease) {
		return "", nil, util.Iif(task.Damaged, errAgentsHeld, errAgentsActive)
	}
	// a command still running may write the task again, a stalled create even recreate it
	if running, err := db.Exist[anorak_model.AgentReceipt](ctx, builder.Eq{"repo_id": repo.ID, "task_index": index, "state": anorak_model.ReceiptRunning}); err != nil {
		return "", nil, err
	} else if running {
		return "", nil, errAgentsBusy
	}

	if !task.Damaged { // a push still on its way to the project can't outlive the task that made it
		if wrote, err := settleProjectOp(ctx, repo, task, ""); err != nil {
			return "", nil, err
		} else if wrote {
			return "", nil, errJournalMoved
		}
	}

	if withBranch = withBranch && task.Branch != ""; withBranch {
		head, err := taskBranchHead(ctx, repo, task.Branch)
		if err != nil {
			return "", nil, err
		}
		withBranch = head != "" // one already gone needs no check
	}
	if withBranch {
		if err := checkTaskBranchDeletable(ctx, doer, repo, task.Branch); err != nil {
			return "", nil, err
		}
	}

	if task.Damaged {
		head = "" // whatever its ref holds
	}
	if j.git != nil {
		if err := journal.Delete(ctx, j.git, index, head); errors.Is(err, journal.ErrConflict) {
			return "", nil, errJournalMoved
		} else if err != nil {
			return "", nil, err
		}
	}
	if j.inStore { // a migration that activated the store may not have cleaned the code repo up yet
		if err := journal.Delete(ctx, repo, index, ""); err != nil {
			return "", nil, err
		}
	}
	var artifacts []string // a copy promoted to the Drive is a doc of its own, and stays
	var artifactDocs []*anorak_model.Doc
	var epics, pilots []int64 // its steps go back to To do; auto pilot following it stops
	paths, err := db.WithTx2(ctx, func(ctx context.Context) ([]string, error) {
		var err error
		if epics, err = anorak_model.TaskStepEpics(ctx, task.ID); err != nil {
			return nil, err
		}
		if pilots, err = anorak_model.StopPilotsOfDeletedTask(ctx, task.ID); err != nil {
			return nil, err
		}
		if err := anorak_model.BumpEpicCards(ctx, epics, false); err != nil {
			return nil, err
		}
		paths, err := anorak_model.DeleteAgentTaskRows(ctx, task)
		if err != nil {
			return nil, err
		}
		artifactDocs, artifacts, err = anorak_model.DeleteDocRowsByTask(ctx, repo.ID, task.ID)
		return paths, err
	})
	if err != nil {
		return "", nil, err
	}
	for _, p := range paths {
		system_model.RemoveStorageWithNotice(ctx, storage.Attachments, "Delete agent task attachment", p)
	}
	removeQueuedFiles(ctx, repo, task, task.Queued)
	removeDocBlobsWithNotice(ctx, artifacts)
	pushDocSearch(artifactDocs...)
	pushEpicCards(epics...)
	pushEpicPilot(pilots...)
	audit.Record(ctx, audit_model.RepositoryAnorakAgentTaskDelete, repo, "task", "#"+strconv.FormatInt(index, 10)+" "+task.Title)
	publishAgentTasks(task.DriverID, task.CreatorID, repo.OwnerID)
	return util.Iif(withBranch, task.Branch, ""), task, nil
}

// checkTaskBranchDeletable refuses, before anything is deleted, a branch the doer may not delete as the branches page
// would, and one with an open pull request, which deleting it would close.
func checkTaskBranchDeletable(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch string) error {
	if err := repo_service.CanDeleteBranch(ctx, repo, branch, doer); errors.Is(err, util.ErrPermissionDenied) { // protected and default branches too
		return agentErr(http.StatusConflict, "branch_kept", "the branch can't be deleted: it is protected, the default branch or not yours to delete")
	} else if err != nil {
		return err
	}
	if open, err := issues_model.HasUnmergedPullRequestsByHeadInfo(ctx, repo.ID, branch); err != nil {
		return err
	} else if open {
		return agentErr(http.StatusConflict, "pull_open", "the branch has an open pull request")
	}
	return nil
}

// deleteTaskBranch deletes the branch of a task already gone, through the branch service, so webhooks and Actions see
// it; a branch already gone is fine, and a failure only keeps it.
func deleteTaskBranch(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch string) {
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		log.Error("delete the branch %q of a deleted task in repo %d: %v", branch, repo.ID, err)
		return
	}
	defer gitRepo.Close()
	if open, err := issues_model.HasUnmergedPullRequestsByHeadInfo(ctx, repo.ID, branch); err != nil || open { // opened since the check
		log.Warn("keep the branch %q of a deleted task in repo %d: open pull request %v, %v", branch, repo.ID, open, err)
		return
	}
	if err := repo_service.DeleteBranch(ctx, doer, repo, gitRepo, branch); err != nil && !git.IsErrBranchNotExist(err) {
		log.Error("delete the branch %q of a deleted task in repo %d: %v", branch, repo.ID, err)
	}
}
