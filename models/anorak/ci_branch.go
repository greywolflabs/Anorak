// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// CIBranchState is how far a task's branch in a CI repo got: reserved before the ref is made, so a crash leaves a row
// to recover from, ready once the ref is the task's, or collision when the name turned out to be someone else's.
type CIBranchState string

const (
	CIBranchReserved  CIBranchState = "reserved"
	CIBranchReady     CIBranchState = "ready"
	CIBranchCollision CIBranchState = "collision"
)

// AgentCIBranch is a task's branch in one of its repo's linked CI repos, the only branch its push token updates there.
type AgentCIBranch struct {
	ID         int64         `xorm:"pk autoincr"`
	TaskID     int64         `xorm:"UNIQUE(task_ci) NOT NULL"`
	RepoID     int64         `xorm:"INDEX NOT NULL"` // the task's repo
	CIRepoID   int64         `xorm:"UNIQUE(task_ci) UNIQUE(ci_branch) NOT NULL"`
	Branch     string        `xorm:"UNIQUE(ci_branch) NOT NULL"`
	BaseSHA    string        `xorm:"VARCHAR(64) NOT NULL"`
	MakerID    int64         `xorm:"NOT NULL DEFAULT 0"` // the driver whose push makes the ref, who may hand the task on before it's ready
	State      CIBranchState `xorm:"VARCHAR(16) NOT NULL"`
	PullID     int64         `xorm:"INDEX NOT NULL DEFAULT 0"`
	MergeNoted bool          `xorm:"NOT NULL DEFAULT false"` // its task's journal has the ci_pull.merged of PullID
	// MergeNoteAfter is the task's head seq when writing that ci_pull.merged began, 0 before: one already written may
	// follow it, should the process have stopped before MergeNoted was set
	MergeNoteAfter int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix    timeutil.TimeStamp `xorm:"created"`
}

func (*AgentCIBranch) TableName() string {
	return "anorak_agent_ci_branch"
}

func init() {
	db.RegisterModel(new(AgentCIBranch))
}

func GetAgentCIBranch(ctx context.Context, taskID, ciRepoID int64) (*AgentCIBranch, bool, error) {
	b := &AgentCIBranch{}
	has, err := db.GetEngine(ctx).Where("task_id = ? AND ci_repo_id = ?", taskID, ciRepoID).Get(b)
	return b, has, err
}

// GetReadyAgentCIBranchByName is the ready row whose branch in CI repo ciRepoID is branch.
func GetReadyAgentCIBranchByName(ctx context.Context, ciRepoID int64, branch string) (*AgentCIBranch, bool, error) {
	b := &AgentCIBranch{}
	has, err := db.GetEngine(ctx).Where("ci_repo_id = ? AND branch = ? AND state = ?", ciRepoID, branch, CIBranchReady).Get(b)
	return b, has, err
}

// ListDriverCIBranches is the ready rows in CI repo ciRepoID of the unarchived tasks driverID drives (any for 0), newest first.
func ListDriverCIBranches(ctx context.Context, ciRepoID, driverID int64) ([]*AgentCIBranch, error) {
	branches := make([]*AgentCIBranch, 0, 2)
	sess := db.GetEngine(ctx).Table("anorak_agent_ci_branch").Select("anorak_agent_ci_branch.*").
		Join("INNER", "anorak_agent_task", "anorak_agent_task.id = anorak_agent_ci_branch.task_id").
		Where("anorak_agent_ci_branch.ci_repo_id = ? AND anorak_agent_ci_branch.state = ?", ciRepoID, CIBranchReady).
		And("anorak_agent_task.archived = ?", false)
	if driverID != 0 { // 0: every driver's
		sess = sess.And("anorak_agent_task.driver_id = ?", driverID)
	}
	return branches, sess.Desc("anorak_agent_ci_branch.id").Find(&branches)
}

// ResetAgentCIBranch reserves a row's branch again from base, for a branch that was promoted or discarded: its old pull
// request is forgotten with it.
func ResetAgentCIBranch(ctx context.Context, id int64, base string, makerID int64) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("base_sha", "maker_id", "state", "pull_id", "merge_noted", "merge_note_after").
		Update(&AgentCIBranch{BaseSHA: base, MakerID: makerID, State: CIBranchReserved})
	return err
}

func ListAgentCIBranches(ctx context.Context, taskID int64) ([]*AgentCIBranch, error) {
	branches := make([]*AgentCIBranch, 0, 2)
	return branches, db.GetEngine(ctx).Where("task_id = ?", taskID).Asc("id").Find(&branches)
}

// InsertAgentCIBranch reserves a task's branch name in a CI repo; the unique keys refuse a second reservation.
func InsertAgentCIBranch(ctx context.Context, b *AgentCIBranch) error {
	b.State = CIBranchReserved
	return db.Insert(ctx, b)
}

func SetAgentCIBranchState(ctx context.Context, id int64, state CIBranchState) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("state").Update(&AgentCIBranch{State: state})
	return err
}

func SetAgentCIBranchMaker(ctx context.Context, id, makerID int64) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("maker_id").Update(&AgentCIBranch{MakerID: makerID})
	return err
}

func SetAgentCIBranchPull(ctx context.Context, id, pullID int64) error {
	_, err := db.GetEngine(ctx).Where("id = ? AND pull_id <> ?", id, pullID).Cols("pull_id", "merge_noted", "merge_note_after").Update(&AgentCIBranch{PullID: pullID})
	return err
}

// ListAgentCIBranchesOfPull is the rows whose pull request is pullID.
func ListAgentCIBranchesOfPull(ctx context.Context, pullID int64) ([]*AgentCIBranch, error) {
	branches := make([]*AgentCIBranch, 0, 1)
	return branches, db.GetEngine(ctx).Where("pull_id = ?", pullID).Asc("id").Find(&branches)
}

// StartAgentCIBranchMergeNote records that writing the merge of the row's pull request pullID began at the task's head seq.
func StartAgentCIBranchMergeNote(ctx context.Context, id, pullID, after int64) error {
	_, err := db.GetEngine(ctx).Where("id = ? AND pull_id = ?", id, pullID).Cols("merge_note_after").Update(&AgentCIBranch{MergeNoteAfter: after})
	return err
}

// NoteAgentCIBranchMerged marks the merge of the row's pull request pullID as written into its task's journal.
func NoteAgentCIBranchMerged(ctx context.Context, id, pullID int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ? AND pull_id = ? AND merge_noted = ?", id, pullID, false).Cols("merge_noted").Update(&AgentCIBranch{MergeNoted: true})
	return n > 0, err
}

func DeleteAgentCIBranches(ctx context.Context, taskID int64) error {
	_, err := db.GetEngine(ctx).Where("task_id = ?", taskID).Delete(new(AgentCIBranch))
	return err
}

// DeleteAgentCIBranchesOf removes the rows a deleted repo is in, as the task's repo or as the CI repo.
func DeleteAgentCIBranchesOf(ctx context.Context, repoID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Or(builder.Eq{"repo_id": repoID}, builder.Eq{"ci_repo_id": repoID})).Delete(new(AgentCIBranch))
	return err
}
