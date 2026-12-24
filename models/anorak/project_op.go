// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"maps"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

type (
	ProjectOpKind  string
	ProjectOpState string
)

const (
	ProjectOpAdd  ProjectOpKind = "add"
	ProjectOpSave ProjectOpKind = "save" // a same-files Work turn's
)

// A row's states. It is live until done or dropped.
const (
	ProjectOpReserved ProjectOpState = "reserved" // its push hasn't passed the fence
	ProjectOpLanding  ProjectOpState = "landing"  // past the pre-receive hook's fence
	ProjectOpLanded   ProjectOpState = "landed"   // the main branch was updated, its event isn't written yet
	ProjectOpDone     ProjectOpState = "done"
	ProjectOpDropped  ProjectOpState = "dropped" // nothing reached the project, for its reason
)

// Why a row was dropped.
const (
	ProjectOpProtected    = "protected"
	ProjectOpBusy         = "busy"
	ProjectOpClash        = "clash"
	ProjectOpInterrupted  = "interrupted"
	ProjectOpNothingToAdd = "nothing_to_add"
	ProjectOpMoved        = "moved" // a save's: git found the main branch elsewhere
)

// ProjectOp is one of the server's own pushes to a project's main branch (docs/anorak/agents.md, "Own branch and Add to
// the project"): what it pushes, how far it got, and everything its event is written from.
type ProjectOp struct {
	ID          int64              `xorm:"pk autoincr"`
	OpID        string             `xorm:"VARCHAR(36) UNIQUE NOT NULL"`
	Kind        ProjectOpKind      `xorm:"VARCHAR(8) NOT NULL"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	TaskID      int64              `xorm:"INDEX NOT NULL"`
	TaskIndex   int64              `xorm:"NOT NULL"`
	LiveKey     int64              `xorm:"UNIQUE NOT NULL"` // the task's ID while live, so a task has one live row; then minus the row's
	DriverID    int64              `xorm:"NOT NULL"`
	Attempt     string             `xorm:"VARCHAR(36) INDEX NOT NULL DEFAULT ''"` // a save's: the attempt whose lease the fence renews
	Gen         int64              `xorm:"NOT NULL DEFAULT 0"`
	RunnerID    int64              `xorm:"NOT NULL DEFAULT 0"`
	Ref         string             `xorm:"NOT NULL"`
	Commit      string             `xorm:"VARCHAR(64) NOT NULL"`
	Parent      string             `xorm:"VARCHAR(64) NOT NULL"`
	Data        string             `xorm:"LONGTEXT NOT NULL"` // the data of the event a landed push writes; a save's are ProjectSaveData
	State       ProjectOpState     `xorm:"VARCHAR(16) INDEX NOT NULL"`
	Reason      string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	Paths       []string           `xorm:"JSON TEXT"` // the files that clashed
	Message     string             `xorm:"TEXT"`      // the hook's words for protected
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedAt   int64              `xorm:"NOT NULL"` // ms
}

func (*ProjectOp) TableName() string { return "anorak_project_op" }

func init() {
	db.RegisterModel(new(ProjectOp))
}

// ErrProjectOpLive refuses a second live row of a task.
var ErrProjectOpLive = errors.New("the task has a live project operation")

// ReserveProjectOp inserts a row as its task's one live row.
func ReserveProjectOp(ctx context.Context, op *ProjectOp) error {
	op.LiveKey, op.State, op.UpdatedAt = op.TaskID, ProjectOpReserved, time.Now().UnixMilli()
	err := db.Insert(ctx, op)
	if err != nil {
		if live, getErr := LiveProjectOp(ctx, op.TaskID); getErr == nil && live != nil {
			return ErrProjectOpLive
		}
	}
	return err
}

// LiveProjectOp is the task's live row, or nil.
func LiveProjectOp(ctx context.Context, taskID int64) (*ProjectOp, error) {
	op, _, err := db.Get[ProjectOp](ctx, builder.Eq{"live_key": taskID})
	return op, err
}

// GetProjectOp is the row of that op ID, or nil.
func GetProjectOp(ctx context.Context, opID string) (*ProjectOp, error) {
	op, _, err := db.Get[ProjectOp](ctx, builder.Eq{"op_id": opID})
	return op, err
}

// StaleProjectOps are the live rows nothing moved since before.
func StaleProjectOps(ctx context.Context, before time.Time) ([]*ProjectOp, error) {
	var ops []*ProjectOp
	return ops, db.GetEngine(ctx).In("state", ProjectOpReserved, ProjectOpLanding, ProjectOpLanded).And("updated_at < ?", before.UnixMilli()).Find(&ops)
}

// Move takes the row to a state, with what else set changes, on condition that it is still in the state and has the
// commit op was read with: of two that race, one does. It reports whether it did; op is then to be read again.
func (op *ProjectOp) Move(ctx context.Context, to ProjectOpState, set map[string]any) (bool, error) {
	cols := map[string]any{"state": to, "updated_at": max(time.Now().UnixMilli(), op.UpdatedAt+1)}
	if to == ProjectOpDone || to == ProjectOpDropped {
		cols["live_key"] = -op.ID
	}
	maps.Copy(cols, set)
	n, err := db.GetEngine(ctx).Table(op).Where(builder.Eq{"id": op.ID, "state": op.State, "`commit`": op.Commit}).Update(cols)
	return n == 1, err
}

// DoneProjectOpsOf are the repo's done rows whose commit is one of commits: the commits Anorak itself put on the main branch.
func DoneProjectOpsOf(ctx context.Context, repoID int64, commits []string) ([]*ProjectOp, error) {
	var ops []*ProjectOp
	if len(commits) == 0 {
		return ops, nil
	}
	return ops, db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "state": ProjectOpDone}).In("`commit`", commits).Find(&ops)
}

// DoneSaveOf is the attempt's done save row, or nil: a save the server already took.
func DoneSaveOf(ctx context.Context, attempt string) (*ProjectOp, error) {
	op, _, err := db.Get[ProjectOp](ctx, builder.Eq{"kind": ProjectOpSave, "attempt": attempt, "state": ProjectOpDone})
	return op, err
}

// IsTaskSave reports whether one of the task's saves put commit on ref, the main branch as it was named then.
func IsTaskSave(ctx context.Context, taskID int64, ref, commit string) (bool, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"task_id": taskID, "kind": ProjectOpSave, "state": ProjectOpDone, "ref": ref, "`commit`": commit}).Exist(new(ProjectOp))
}

// TaskSaveOf is the task's done save of commit, nil when it has none.
func TaskSaveOf(ctx context.Context, taskID int64, commit string) (*ProjectOp, error) {
	op, _, err := db.Get[ProjectOp](ctx, builder.Eq{"task_id": taskID, "kind": ProjectOpSave, "state": ProjectOpDone, "`commit`": commit})
	return op, err
}

// TaskSaves are the task's done saves, newest first, at most limit.
func TaskSaves(ctx context.Context, taskID int64, limit int) ([]*ProjectOp, error) {
	var ops []*ProjectOp
	return ops, db.GetEngine(ctx).Where(builder.Eq{"task_id": taskID, "kind": ProjectOpSave, "state": ProjectOpDone}).OrderBy("id DESC").Limit(limit).Find(&ops)
}
