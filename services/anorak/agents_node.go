// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"

	"xorm.io/builder"
)

// StartNodeTask starts a pipeline's agent node as a task doer
// drives, with prompt as its instruction, once per key: the same key answers the task it started.
func StartNodeTask(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, title, prompt string, model agent.AIModel, start NodeStart, key string) (*AgentCommandResult, error) {
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	return RunAgentCommand(ctx, doer, perm, repo, 0, AgentCommand{
		Op: OpCreate, IdempotencyKey: key, Title: title, Text: prompt, BaseBranch: repo.DefaultBranch,
		Engine: model.Engine, Model: model.Model, Effort: model.Effort, ModelServer: model.Server, ServerSource: model.ServerSource, Node: &start,
	})
}

// AgentTaskHidden reports whether the task at index is hidden from someone with perm on its repo: a node task shows only
// to those who read the repo's Actions, as its run's other details do, and a pull request's reviews only to those who read
// its pull requests, as they hold its text and replies. A task that doesn't exist isn't hidden.
func AgentTaskHidden(ctx context.Context, perm access_model.Permission, repoID, index int64) (bool, error) {
	task, has, err := anorak_model.GetAgentTask(ctx, repoID, index)
	if err != nil || !has {
		return false, err
	}
	return TaskHidden(perm, task), nil
}

// TaskHidden is AgentTaskHidden for a task already read.
func TaskHidden(perm access_model.Permission, task *anorak_model.AgentTask) bool {
	return task.NodeRunID != 0 && !perm.CanRead(unit_model.TypeActions) || task.PullID != 0 && !perm.CanRead(unit_model.TypePullRequests)
}

// ServerDriven is whether only the server drives the task: a pipeline's node, or a pull request's reviews. Neither is a
// person's work.
func ServerDriven(task *anorak_model.AgentTask) bool {
	return task.NodeRunID != 0 || task.PullID != 0
}

// NodeTaskEnded is whether the task's pipeline is done with it, which a person's task always is.
func NodeTaskEnded(ctx context.Context, task *anorak_model.AgentTask) (bool, error) {
	ended, err := nodeTasksEnded(ctx, task.RepoID, []*anorak_model.AgentTask{task})
	return task.NodeRunID == 0 || ended[task.Index], err
}

// nodeTasksEnded answers which of the repo's node tasks their pipeline is done with, so people may delete them: the
// Actions task of the reservation naming it has its result saved, which a restart can't take back; with no reservation
// naming it yet, as between its creation and the executor recording it, its run has ended or is gone.
func nodeTasksEnded(ctx context.Context, repoID int64, tasks []*anorak_model.AgentTask) (map[int64]bool, error) {
	ended := map[int64]bool{}
	var indexes, runIDs []int64
	for _, t := range tasks {
		if t.NodeRunID != 0 {
			indexes, runIDs = append(indexes, t.Index), append(runIDs, t.NodeRunID)
		}
	}
	if len(indexes) == 0 {
		return ended, nil
	}
	var reservations []*anorak_model.NodeTask
	if err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}.And(builder.In("agent_task_index", indexes))).Find(&reservations); err != nil {
		return nil, err
	}
	actionsTaskOf := make(map[int64]int64, len(reservations))
	actionsTaskIDs := make([]int64, 0, len(reservations))
	for _, r := range reservations {
		actionsTaskOf[r.AgentTaskIndex] = r.ActionsTaskID
		actionsTaskIDs = append(actionsTaskIDs, r.ActionsTaskID)
	}
	actionsTasks := map[int64]*actions_model.ActionTask{}
	if len(actionsTaskIDs) > 0 {
		if err := db.GetEngine(ctx).In("id", actionsTaskIDs).Cols("id", "status").Find(&actionsTasks); err != nil {
			return nil, err
		}
	}
	runs := map[int64]*actions_model.ActionRun{}
	if err := db.GetEngine(ctx).In("id", runIDs).Cols("id", "status").Find(&runs); err != nil {
		return nil, err
	}
	for _, t := range tasks {
		if t.NodeRunID == 0 {
			continue
		}
		if id, ok := actionsTaskOf[t.Index]; ok {
			at := actionsTasks[id]
			ended[t.Index] = at == nil || at.Status.IsDone()
		} else {
			run := runs[t.NodeRunID]
			ended[t.Index] = run == nil || run.Status.IsDone()
		}
	}
	return ended, nil
}

// publishNodeTaskEnded tells the page of the node task the Actions task ran, if it ran one, that its result is saved,
// so the page offers to delete it.
func publishNodeTaskEnded(ctx context.Context, actionsTaskID int64) error {
	res, err := anorak_model.GetNodeTask(ctx, actionsTaskID)
	if err != nil || res == nil {
		return err
	}
	index := res.AgentTaskIndex
	if index == 0 { // created without being stored, as when Anorak stopped in between
		repo, err := repo_model.GetRepositoryByID(ctx, res.RepoID)
		if repo_model.IsErrRepoNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		if index, err = createdNodeTask(ctx, repo, res); err != nil || index == 0 {
			return err
		}
	}
	publishStateHint(res.RepoID, index)
	return nil
}
