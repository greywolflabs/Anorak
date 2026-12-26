// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/services/cron"

	"xorm.io/builder"
)

// registerReconcileAgentsTask is replaced in tests, which load no locale for the tasks' names. Leases expire on their
// own short schedule, so a turn whose runner went away gets its next attempt within seconds.
var registerReconcileAgentsTask = func() error {
	if err := cron.RegisterTask("anorak_reconcile_agents", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 1m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return ReconcileAgents(ctx) }); err != nil {
		return err
	}
	return cron.RegisterTask("anorak_expire_agent_leases", &cron.BaseConfig{Enabled: true, Schedule: "@every 10s"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return expireAgentLeases(ctx) })
}

var registerSweepAgentSavesTask = func() error {
	return cron.RegisterTask("anorak_sweep_agent_saves", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 10m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return sweepAgentSaves(ctx) })
}

// ReconcileAgents repairs what a crash or a missed step left behind, as docs/anorak/agents.md ("Crashes and
// reconciliation") lists: projections behind their journal, including inactive tasks and refs with no projection yet,
// events not yet published, pending stops, leases left expiring or past their expiry, receipts whose command is
// already written, and pull request reviews lost on the way.
func ReconcileAgents(ctx context.Context) error {
	sweepAgentDeltas(2 * time.Minute)
	if err := deleteExpiredRunnerTokens(ctx); err != nil {
		return err
	}
	if err := anorak_model.DeleteOldModelServerChecks(ctx); err != nil {
		return err
	}
	if err := anorak_model.DeleteOldACPAgentChecks(ctx); err != nil {
		return err
	}
	if err := catchUpChangedTasks(ctx); err != nil {
		return err
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return err
	}
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where("damaged = ? AND (status IN (?, ?, ?) OR published_seq < head_seq OR pending_stop <> '')", false,
		agent.StatusQueued, agent.StatusRunning, agent.StatusNeedsYou).Find(&tasks); err != nil {
		return err
	}
	repos := map[int64]*repo_model.Repository{}
	repoOf := func(id int64) *repo_model.Repository {
		if repos[id] == nil {
			repos[id], _ = repo_model.GetRepositoryByID(ctx, id)
		}
		return repos[id]
	}
	journals := map[int64]*agentJournal{} // resolved once per repo for the pass
	journalOf := func(repo *repo_model.Repository) (*agentJournal, error) {
		if journals[repo.ID] == nil {
			j, err := resolveAgentJournal(ctx, repo)
			if err != nil {
				return nil, err
			}
			journals[repo.ID] = j
		}
		return journals[repo.ID], nil
	}
	checked := map[int64]bool{} // tasks whose added repos' branches this pass looked at
	for _, t := range tasks {
		repo := repoOf(t.RepoID)
		if repo == nil {
			continue
		}
		j, err := journalOf(repo)
		if err != nil {
			logAgentError("journal", repo, t.Index, err)
			continue
		}
		task, _, err := catchUpTask(ctx, repo, j, t.Index)
		if err != nil || task == nil {
			logAgentError("catch up", repo, t.Index, err)
			continue
		}
		logAgentError("publish", repo, task.Index, publishAgentTask(ctx, repo, j, task))
		if task.PendingStop == "" && task.Status.IsActive() {
			// a look without the lock first, so most tasks take none; stopDeletedDriver decides
			if exists, err := db.Exist[user_model.User](ctx, builder.Eq{"id": task.DriverID}); err != nil {
				logAgentError("driver", repo, task.Index, err)
			} else if !exists {
				if beforeDriverCheck != nil {
					beforeDriverCheck()
				}
				logAgentError("deleted driver", repo, task.Index, stopDeletedDriver(ctx, repo, task.Index))
			} else if !instance.Allows(task.DriverID) {
				logAgentError("driver the policy leaves out", repo, task.Index, stopRevokedDriver(ctx, repo, task.Index))
			}
		}
		if task.PendingStop != "" {
			logAgentError("pending stop", repo, task.Index, writePendingStop(ctx, repo, task.Index))
		} else if task.Phase == agent.PhaseBuild && task.Status == agent.StatusQueued {
			logAgentError("task branch", repo, task.Index, ensureTaskBranch(ctx, repo, task.Index))
			logAgentError("added repo branches", repo, task.Index, ensureTaskRepoBranches(ctx, repo, task.Index)) // outside every lock
			checked[task.ID] = true
		}
	}
	if err := endAppsWithoutHost(ctx); err != nil {
		return err
	}
	reconcileTaskRepos(ctx, checked)
	reconcileAddedPulls(ctx)
	reconcilePullReviews(ctx)
	resumeMergeRuns(ctx)

	unlinkTransferredIssues(ctx, 0)
	if err := anorak_model.DeleteOrphanAgentIssueLinks(ctx); err != nil {
		return err
	}
	if err := anorak_model.DeleteOrphanAgentMadeIssues(ctx); err != nil {
		return err
	}
	if err := anorak_model.DeleteOrphanAgentMadeComments(ctx); err != nil {
		return err
	}
	noteMadeIssues(ctx)
	syncDueTaskIssues(ctx)
	syncMakingEpics(ctx)
	syncDueEpicChecklists(ctx)
	syncEpicBoards(ctx)
	syncDueEpicCards(ctx)
	syncPilotEpics(ctx)
	if err := syncDuePullLines(ctx); err != nil {
		return err
	}

	if err := settleStaleProjectOps(ctx); err != nil {
		return err
	}
	notifyAgentSaves(ctx, 0)
	if err := expireAgentLeases(ctx); err != nil {
		return err
	}

	var receipts []*anorak_model.AgentReceipt
	if err := db.GetEngine(ctx).Where("state = ? AND claimed_at < ?", anorak_model.ReceiptRunning, time.Now().Add(-receiptClaim).UnixMilli()).Find(&receipts); err != nil {
		return err
	}
	for _, r := range receipts {
		e, has, err := anorak_model.FindAgentEventByClientKey(ctx, r.RepoID, 0, r.ClientKey)
		if err != nil || !has {
			continue // never written, so it stays running and keeps its reserved index
		}
		task, has, err := db.GetByID[anorak_model.AgentTask](ctx, e.TaskID)
		if err != nil || !has {
			continue
		}
		repo := repoOf(task.RepoID)
		if repo == nil {
			continue
		}
		j, err := journalOf(repo)
		if err != nil {
			logAgentError("journal", repo, task.Index, err)
			continue
		}
		result, err := writtenResult(ctx, repo, j, task, e)
		if err == nil && result == nil {
			continue
		}
		if err == nil {
			result.Replayed = false
			_, err = finishReceipt(ctx, r, result)
		}
		logAgentError("finish receipt", repo, task.Index, err)
	}
	_, err = db.GetEngine(ctx).Where("state = ? AND done_unix < ?", anorak_model.ReceiptDone, time.Now().Add(-24*time.Hour).Unix()).Delete(new(anorak_model.AgentReceipt))
	return err
}

// writtenResult is the result a receipt's written command gives: from its commit, or for an Add to the project, whose
// event is only its start, from its row, nil until that is settled.
func writtenResult(ctx context.Context, repo *repo_model.Repository, j *agentJournal, task *anorak_model.AgentTask, e *anorak_model.AgentEvent) (*AgentCommandResult, error) {
	opID, err := projectOpOf(ctx, repo, task, e)
	if err != nil {
		return nil, err
	}
	if opID == "" {
		return resultFromCommit(ctx, j, task.Index, e.Commit)
	}
	result, err := projectOpResult(ctx, task, opID)
	if errors.Is(err, errAgentsBusy) {
		return nil, nil //nolint:nilnil // a later pass settles it
	}
	return result, err
}

// writePendingStop writes the task.stopped a database transaction decided, for a transfer or an archive.
func writePendingStop(ctx context.Context, repo *repo_model.Repository, index int64) error {
	_, err := appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil || task.PendingStop == "" {
			return &writePlan{done: true}, nil
		}
		due, err := pendingStopDue(ctx, task)
		if err != nil {
			return nil, err
		}
		if !due {
			task.PendingStop = ""
			return &writePlan{done: true}, anorak_model.UpdateAgentTaskCols(ctx, task, "pending_stop")
		}
		return &writePlan{events: stopEvents(task, task.PendingStop)}, nil
	})
	return err
}

// unlinkTransferredIssues writes the issue.unlinked of every link a transfer marked, of one repo or of every repo for 0.
func unlinkTransferredIssues(ctx context.Context, repoID int64) {
	tasks, err := anorak_model.TasksWithPendingAgentIssueUnlinks(ctx, repoID)
	if err != nil {
		log.Error("%s pending issue unlinks: %v", logPrefix, err)
		return
	}
	for _, t := range tasks {
		repo, err := repo_model.GetRepositoryByID(ctx, t.RepoID)
		if err != nil {
			log.Error("%s pending issue unlinks of task %d: %v", logPrefix, t.ID, err)
			continue
		}
		logAgentError("pending issue unlinks", repo, t.Index, writePendingUnlinks(ctx, repo, t.Index))
	}
}

// writePendingUnlinks writes, as the system, the issue.unlinked of each of a task's links a transfer marked.
func writePendingUnlinks(ctx context.Context, repo *repo_model.Repository, index int64) error {
	written, err := appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return &writePlan{done: true}, nil
		}
		ids, err := anorak_model.PendingAgentIssueUnlinks(ctx, task.ID)
		if err != nil {
			return nil, err
		}
		events := make([]agent.Envelope, 0, len(ids))
		for _, id := range ids {
			data, _ := json.Marshal(agent.IssueUnlinked{IssueID: id, Reason: agent.IssueUnlinkTransferred})
			events = append(events, agent.Envelope{Kind: agent.KindIssueUnlinked, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data})
		}
		return &writePlan{events: events}, nil
	})
	if err != nil || written.task == nil || !needsPullLines(written.task) {
		return err
	}
	return syncTaskPullLines(ctx, repo, index)
}

// syncDuePullLines writes the issue lines of every task whose lines wait for a write or failed last time.
func syncDuePullLines(ctx context.Context) error {
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where("damaged = ? AND (pull_lines_seq > pull_lines_done OR pull_lines_failed = ?)", false, true).
		Cols("id", "repo_id", "`index`").Find(&tasks); err != nil {
		return err
	}
	for _, t := range tasks {
		repo, err := repo_model.GetRepositoryByID(ctx, t.RepoID)
		if err != nil {
			log.Error("%s pull request lines of task %d: %v", logPrefix, t.ID, err)
			continue
		}
		logAgentError("pull request lines", repo, t.Index, syncTaskPullLines(ctx, repo, t.Index))
	}
	return nil
}

// pendingStopDue reports whether a task's pending stop still applies: the task is active, and a deleted driver's stop
// only while the task's driver is gone, as it may have changed drivers since the deletion marked it.
func pendingStopDue(ctx context.Context, task *anorak_model.AgentTask) (bool, error) {
	if task.PendingStop == "" || !task.Status.IsActive() {
		return false, nil
	}
	if task.PendingStop == "driver_deleted" {
		exists, err := db.Exist[user_model.User](ctx, builder.Eq{"id": task.DriverID})
		return !exists, err
	}
	return true, nil
}

// expireAgentLeases ends leases past their expiry, the leases of unregistered runners, and leases a crash left
// expiring, each with lease.lost through the write path.
func expireAgentLeases(ctx context.Context) error {
	// a lease of an unregistered runner, such as one granted while it was unregistered, can never be renewed
	if _, err := db.GetEngine(ctx).Table(new(anorak_model.AgentLease)).Where("state = ? AND runner_id NOT IN (SELECT id FROM anorak_agent_runner)", anorak_model.LeaseActive).
		Update(map[string]any{"state": anorak_model.LeaseExpiring}); err != nil {
		return err
	}
	var leases []*anorak_model.AgentLease
	if err := db.GetEngine(ctx).Where("state = ? OR (state = ? AND expires_at <= ?)", anorak_model.LeaseExpiring, anorak_model.LeaseActive, time.Now().UnixMilli()).Find(&leases); err != nil {
		return err
	}
	for _, lease := range leases {
		repo, err := repo_model.GetRepositoryByID(ctx, lease.RepoID)
		if err != nil {
			log.Error("%s agents expire lease of repo %d: %v", logPrefix, lease.RepoID, err)
			continue
		}
		logAgentError("expire lease", repo, lease.TaskID, ExpireLease(ctx, repo, lease))
	}
	return nil
}

// beforeDriverCheck lets a test change a task between reconciliation finding its driver gone and the locked check.
var beforeDriverCheck func()

// stopDeletedDriver stops an active task whose driver no longer exists, such as one a user deletion missed because
// its projection was behind. It decides under the write path's lock, on the task as the journal has it, so a task
// that changed drivers since reconciliation read it is left alone.
func stopDeletedDriver(ctx context.Context, repo *repo_model.Repository, index int64) error {
	_, err := appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil || task.PendingStop != "" || !task.Status.IsActive() {
			return &writePlan{done: true}, nil
		}
		exists, err := db.Exist[user_model.User](ctx, builder.Eq{"id": task.DriverID})
		if err != nil || exists {
			return &writePlan{done: true}, err
		}
		return &writePlan{events: stopEvents(task, "driver_deleted")}, nil
	})
	return err
}

// stopRevokedDriver stops an active task whose driver the agent policy no longer lets use agents, which the policy's
// change marked unless the task started in between.
func stopRevokedDriver(ctx context.Context, repo *repo_model.Repository, index int64) error {
	_, err := appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil || task.PendingStop != "" || !task.Status.IsActive() {
			return &writePlan{done: true}, nil
		}
		instance, err := anorak_model.GetAgentInstance(ctx)
		if err != nil || instance.Allows(task.DriverID) {
			return &writePlan{done: true}, err
		}
		return &writePlan{events: stopEvents(task, anorak_model.StopAccessRevoked)}, nil
	})
	return err
}

// stopEvents are the events that stop an active task, voiding its pending approval first.
func stopEvents(task *anorak_model.AgentTask, reason string) []agent.Envelope {
	system := agent.Actor{Type: agent.ActorSystem}
	var events []agent.Envelope
	if task.PendingApproval != "" {
		data, _ := json.Marshal(agent.ApprovalVoided{RequestID: task.PendingApproval, Reason: "stopped"})
		events = append(events, agent.Envelope{Kind: agent.KindApprovalVoided, Actor: system, Data: data})
	}
	data, _ := json.Marshal(agent.TaskStopped{Reason: reason})
	return append(events, agent.Envelope{Kind: agent.KindTaskStopped, Actor: system, Data: data})
}

func init() {
	anorak_model.CatchUpAgentTasks = catchUpRepoAgentTasks
}

// catchUpRepoAgentTasks brings every task of the repo up to its journal, for a fence, also those whose ref is gone.
func catchUpRepoAgentTasks(ctx context.Context, repoID int64) error {
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if err != nil {
		return err
	}
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return err
	}
	return catchUpAgentTasksIn(ctx, repo, j)
}

// catchUpAgentTasksIn catches up every task of the repo in j, and again where the journals went if they moved.
func catchUpAgentTasksIn(ctx context.Context, repo *repo_model.Repository, j *agentJournal) error {
	return j.stably(ctx, func() error {
		indexes, err := projectedAndJournalIndexes(ctx, repo, j)
		if err != nil {
			return err
		}
		for _, index := range indexes {
			if _, _, err := catchUpTask(ctx, repo, j, index); err != nil {
				return err
			}
		}
		return nil
	})
}

// projectedAndJournalIndexes are the repo's projected tasks with history, read first, and its journal's tasks.
func projectedAndJournalIndexes(ctx context.Context, repo *repo_model.Repository, j *agentJournal) ([]int64, error) {
	projected, err := anorak_model.AgentTaskIndexesWithHistory(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	journaled, err := j.list(ctx)
	if err != nil {
		return nil, err
	}
	agentJournalStep("listed")
	indexes := slices.Concat(projected, journaled)
	slices.Sort(indexes)
	return slices.Compact(indexes), nil
}

// catchUpSweepAfter is where the next pass's look at repos without tasks starts, and catchUpSweepSize how many it takes.
var (
	catchUpSweepAfter atomic.Int64
	catchUpSweepSize  = 50
)

// catchUpChangedTasks compares every task ref, in every repo with tasks, with its projection, in one git call per
// repo, and catches up the ones that differ or have no projection yet. Every repo has the Agents unit, so each pass
// looks at a few of the others in turn, finding again a journal whose rows a restored database lost, without every
// repo costing a git call every minute.
func catchUpChangedTasks(ctx context.Context) error {
	var repoIDs, swept []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Distinct("repo_id").Find(&repoIDs); err != nil {
		return err
	}
	if err := db.GetEngine(ctx).Table(new(repo_model.RepoUnit)).Where("type = ? AND repo_id > ?", unit_model.TypeAgents, catchUpSweepAfter.Load()).
		OrderBy("repo_id").Limit(catchUpSweepSize).Cols("repo_id").Find(&swept); err != nil {
		return err
	}
	if len(swept) < catchUpSweepSize {
		catchUpSweepAfter.Store(0)
	} else {
		catchUpSweepAfter.Store(swept[len(swept)-1])
	}
	repoIDs = slices.Concat(repoIDs, swept)
	slices.Sort(repoIDs)
	for _, id := range slices.Compact(repoIDs) {
		repo, err := repo_model.GetRepositoryByID(ctx, id)
		if err != nil {
			continue
		}
		j, err := resolveAgentJournal(ctx, repo)
		if err != nil {
			logAgentError("journal", repo, 0, err)
			continue
		}
		logAgentError("catch up", repo, 0, j.stably(ctx, func() error { return catchUpChangedTasksIn(ctx, repo, j) }))
	}
	return nil
}

// catchUpChangedTasksIn catches up the repo's tasks whose journal head differs from their projection, or is gone.
func catchUpChangedTasksIn(ctx context.Context, repo *repo_model.Repository, j *agentJournal) error {
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where("repo_id = ?", repo.ID).Cols("`index`", "head_commit", "damaged").Find(&tasks); err != nil {
		return err
	}
	heads, err := j.heads(ctx)
	if err != nil {
		return err
	}
	projected := map[int64]string{}
	for _, t := range tasks {
		projected[t.Index] = t.HeadCommit
	}
	changed := []int64{}
	for index, head := range heads {
		if projected[index] != head {
			changed = append(changed, index)
		}
	}
	for _, t := range tasks {
		if _, has := heads[t.Index]; !has && t.HeadCommit != "" && !t.Damaged {
			changed = append(changed, t.Index) // its ref is gone, which marks it damaged
		}
	}
	for _, index := range changed {
		if _, _, err := catchUpTask(ctx, repo, j, index); err != nil {
			logAgentError("catch up", repo, index, err)
		}
	}
	return nil
}

// RebuildAgentTasks rebuilds a repo's projection from its task refs alone, for a lost database. Leases are never
// restored, a task found active is stopped as recovered, and the repo's task index allocator restarts above its
// highest task ref. Generations restart above the journal's, since the projection keeps the highest one.
func RebuildAgentTasks(ctx context.Context, repo *repo_model.Repository) error {
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return err
	}
	return rebuildAgentTasks(ctx, repo, j)
}

// rebuildAgentTasks rebuilds from j, and again where the journals are if they moved during the pass.
func rebuildAgentTasks(ctx context.Context, repo *repo_model.Repository, j *agentJournal) error {
	return j.stably(ctx, func() error { return rebuildAgentTasksOnce(ctx, repo, j) })
}

func rebuildAgentTasksOnce(ctx context.Context, repo *repo_model.Repository, j *agentJournal) error {
	indexes, err := projectedAndJournalIndexes(ctx, repo, j)
	if err != nil {
		return err
	}
	var highest int64
	for _, index := range indexes {
		highest = max(highest, index)
		task, _, err := catchUpTaskWith(ctx, repo, j, index, false)
		if err != nil {
			return err
		}
		if task == nil || task.Damaged || !task.Status.IsActive() {
			continue
		}
		task.PendingStop = "recovered"
		if err := anorak_model.UpdateAgentTaskCols(ctx, task, "pending_stop"); err != nil {
			return err
		}
		if err := writePendingStop(ctx, repo, index); err != nil {
			return err
		}
	}
	return db.SyncMaxResourceIndex(ctx, "anorak_agent_task_index", repo.ID, highest)
}

// reconcileTaskRepos makes the branches of added repos named and not made yet, in tasks of any status, but those
// checked already.
func reconcileTaskRepos(ctx context.Context, checked map[int64]bool) {
	if !addedReposOn() {
		return
	}
	ids, err := anorak_model.AgentTaskIDsWithRepoWork(ctx)
	if err != nil {
		log.Error("%s tasks with added repo branches to make: %v", logPrefix, err)
		return
	}
	for _, id := range ids {
		if checked[id] {
			continue
		}
		task, has, err := db.GetByID[anorak_model.AgentTask](ctx, id)
		if err != nil || !has || task.Damaged {
			continue
		}
		repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
		if err != nil {
			continue
		}
		logAgentError("added repo branches", repo, task.Index, ensureTaskRepoBranches(ctx, repo, task.Index))
	}
}
