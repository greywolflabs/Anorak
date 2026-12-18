// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"

	"xorm.io/builder"
)

// TaskRepoState is how far an added repo's task branch got. The journal moves a row through reserved, creating and
// ready; reconciliation alone sets collision and missing, which it finds again after a rebuild.
type TaskRepoState string

const (
	TaskRepoReserved  TaskRepoState = "reserved"
	TaskRepoCreating  TaskRepoState = "creating"
	TaskRepoReady     TaskRepoState = "ready"
	TaskRepoCollision TaskRepoState = "collision"
	TaskRepoMissing   TaskRepoState = "missing"
)

// AgentTaskRepo is a repo a task changes besides its home repo, projected from the journal's repo.* kinds
// (docs/anorak/agents.md, "Added repos"). Removing and adding a repo again flips its one row; the journal keeps the history.
type AgentTaskRepo struct {
	ID            int64         `xorm:"pk autoincr"`
	OwnerID       int64         `xorm:"INDEX NOT NULL"` // the home repo's, which a transfer moves with the other agent rows
	RepoID        int64         `xorm:"INDEX NOT NULL"` // the home repo
	TaskID        int64         `xorm:"UNIQUE(task_repo) NOT NULL"`
	AddedRepoID   int64         `xorm:"UNIQUE(task_repo) INDEX NOT NULL"`
	FullNameAtAdd string        `xorm:"NOT NULL"`
	Folder        string        `xorm:"NOT NULL"`
	Position      int           `xorm:"NOT NULL DEFAULT 0"` // the merge order, in which home is 0
	BaseBranch    string        `xorm:"NOT NULL"`
	Branch        string        `xorm:"NOT NULL DEFAULT ''"`
	BranchSHA     string        `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	PublicName    string        `xorm:"NOT NULL DEFAULT ''"`
	State         TaskRepoState `xorm:"VARCHAR(16) NOT NULL"`
	// CreateStartedUnix is repo.branch_creating's time, in seconds, after which the driver's create push makes the branch the task's
	CreateStartedUnix int64  `xorm:"NOT NULL DEFAULT 0"`
	CheckpointSHA     string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	Used              bool   `xorm:"NOT NULL DEFAULT false"`
	Removed           bool   `xorm:"NOT NULL DEFAULT false"`
	PRIndex           int64  `xorm:"NOT NULL DEFAULT 0"` // the pull request repo_pr.opened last named
	MergedSHA         string `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	AddedSeq          int64  `xorm:"NOT NULL DEFAULT 0"` // the seq of the repo.added the row is of, which tells one add of the repo from another
}

func (*AgentTaskRepo) TableName() string { return "anorak_agent_task_repo" }

func init() {
	db.RegisterModel(new(AgentTaskRepo))
}

// ListAgentTaskRepos is a task's rows, removed ones included, in merge order.
func ListAgentTaskRepos(ctx context.Context, taskID int64) ([]*AgentTaskRepo, error) {
	rows := make([]*AgentTaskRepo, 0, 2)
	return rows, db.GetEngine(ctx).Where("task_id = ?", taskID).OrderBy("position, id").Find(&rows)
}

func GetAgentTaskRepo(ctx context.Context, taskID, addedRepoID int64) (*AgentTaskRepo, bool, error) {
	return db.Get[AgentTaskRepo](ctx, builder.Eq{"task_id": taskID, "added_repo_id": addedRepoID})
}

// SaveAgentTaskRepo inserts a row, or writes every column of the one it names by ID.
func SaveAgentTaskRepo(ctx context.Context, row *AgentTaskRepo) error {
	if row.ID == 0 {
		return db.Insert(ctx, row)
	}
	_, err := db.GetEngine(ctx).ID(row.ID).AllCols().Update(row)
	return err
}

// SetAgentTaskRepoState moves a row from one state to another, reporting whether it was still in the first: only
// reconciliation sets collision and missing, which the journal doesn't hold.
func SetAgentTaskRepoState(ctx context.Context, id int64, from, to TaskRepoState) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "state": from}).Cols("state").Update(&AgentTaskRepo{State: to})
	return n > 0, err
}

// ListAgentTaskReposOfBranch are the current rows of other tasks naming a branch in a repo, which a new name must
// not take before it is made.
func ListAgentTaskReposOfBranch(ctx context.Context, addedRepoID int64, branch string) ([]*AgentTaskRepo, error) {
	var rows []*AgentTaskRepo
	return rows, db.GetEngine(ctx).Where(builder.Eq{"added_repo_id": addedRepoID, "branch": branch, "removed": false}).Find(&rows)
}

// AgentTaskIDsWithRepoWork are the tasks with a current row whose branch isn't made, or is lost or taken, for
// reconciliation's pass.
func AgentTaskIDsWithRepoWork(ctx context.Context) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table(new(AgentTaskRepo)).Distinct("task_id").
		Where(builder.Eq{"removed": false}.And(builder.Neq{"branch": ""}).And(builder.In("state", TaskRepoReserved, TaskRepoCreating))).
		Find(&ids)
}

// ListAgentTaskReposOfPull are the current rows whose recorded pull request in a repo is index.
func ListAgentTaskReposOfPull(ctx context.Context, addedRepoID, index int64) ([]*AgentTaskRepo, error) {
	var rows []*AgentTaskRepo
	return rows, db.GetEngine(ctx).Where(builder.Eq{"added_repo_id": addedRepoID, "pr_index": index, "removed": false}).Find(&rows)
}

// ListUnrecordedAgentTaskRepoPulls are the pull requests a current row may not have recorded: from its branch inside its
// repo, open or merged after the one it has, not its own; and its own, merged without a recorded merge. Whether its
// base is the row's is the caller's to check.
func ListUnrecordedAgentTaskRepoPulls(ctx context.Context) ([]int64, error) {
	var ids []int64
	err := db.GetEngine(ctx).Table("pull_request").Distinct("pull_request.id").
		Join("INNER", "issue", "issue.id = pull_request.issue_id").
		Join("INNER", "anorak_agent_task_repo", "anorak_agent_task_repo.added_repo_id = pull_request.base_repo_id").
		Join("INNER", "anorak_agent_task", "anorak_agent_task.id = anorak_agent_task_repo.task_id").
		Where(builder.Eq{"anorak_agent_task_repo.removed": false, "anorak_agent_task.damaged": false}.
			And(builder.Neq{"anorak_agent_task_repo.branch": ""}).
			And(builder.Or(
				builder.Expr("pull_request.head_repo_id = pull_request.base_repo_id AND pull_request.head_branch = anorak_agent_task_repo.branch AND pull_request.flow = 0 AND pull_request.`index` <> anorak_agent_task_repo.pr_index").
					And(builder.Or(builder.Eq{"issue.is_closed": false}, builder.Eq{"pull_request.has_merged": true}.And(builder.Expr("pull_request.`index` > anorak_agent_task_repo.pr_index")))),
				builder.Expr("pull_request.`index` = anorak_agent_task_repo.pr_index").And(builder.Eq{"pull_request.has_merged": true, "anorak_agent_task_repo.merged_sha": ""}),
			))).
		Find(&ids)
	return ids, err
}

// AgentTaskIDsMergeRunning are the tasks whose latest Merge all run hasn't stopped or finished.
func AgentTaskIDsMergeRunning(ctx context.Context) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table("anorak_agent_task").Cols("id").Where(builder.Eq{"merge_state": "running", "damaged": false}).Find(&ids)
}
