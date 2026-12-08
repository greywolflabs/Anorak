// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strconv"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// An epic's state (docs/anorak/agents.md, "Epics"): reserved and being made, made, or made in part.
const (
	EpicMaking     = "making"
	EpicReady      = "ready"
	EpicIncomplete = "incomplete"
	EpicUnmaking   = "unmaking" // being made a single issue again
	EpicSingle     = "single"   // made a single issue again: the row stays so a retried request answers the same
)

// Where an epic's board is when it isn't the owner's, as the Epic section says.
const (
	EpicBoardRepo    = "repo"    // a project in the repo, as the editor can't make one for the owner
	EpicBoardNone    = "none"    // no project: the repo's Projects are off
	EpicBoardDeleted = "deleted" // deleted by hand
)

// AgentEpic is an epic a task made: an issue with Anorak's steps block, its step issues and its project. A task makes at
// most one at a time (MakerKey), reserved with State making before any piece is made, so a crash carries on from the
// pieces recorded. It outlives its task, then naming none.
type AgentEpic struct {
	ID          int64  `xorm:"pk autoincr"`
	IssueID     int64  `xorm:"INDEX NOT NULL DEFAULT 0"` // 0 until chosen or made; one epic per issue, kept under the maker's lock
	RepoID      int64  `xorm:"INDEX NOT NULL"`           // the epic's and the maker's repo
	OwnerID     int64  `xorm:"INDEX NOT NULL"`
	MakerKey    string `xorm:"VARCHAR(32) UNIQUE NOT NULL"` // EpicMakerKey of the task that made it
	MakerTaskID int64  `xorm:"INDEX NOT NULL DEFAULT 0"`    // 0 once the task is deleted
	MakerIndex  int64  `xorm:"NOT NULL"`
	EditorID    int64  `xorm:"NOT NULL"` // the maker's driver when it was made, as whom Anorak edits the epic's body
	State       string `xorm:"VARCHAR(16) INDEX NOT NULL"`
	MadeFrom    string `xorm:"VARCHAR(8) NOT NULL"` // plan or turn
	RevisionID  string `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"`
	// Making are the steps to make while State is making, each step's issue given by its step row once made
	Making         []agent.Step `xorm:"JSON TEXT"`
	StepCount      int          `xorm:"NOT NULL DEFAULT 0"`     // the steps it was to have, so an incomplete one says which are missing
	ProjectDecided bool         `xorm:"NOT NULL DEFAULT false"` // the board was made, or found not to be makeable
	ProjectID      int64        `xorm:"NOT NULL DEFAULT 0"`
	ProjectNote    string       `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"` // EpicBoardRepo, EpicBoardNone or EpicBoardDeleted
	ColTodo        int64        `xorm:"NOT NULL DEFAULT 0"`
	ColDoing       int64        `xorm:"NOT NULL DEFAULT 0"`
	ColDone        int64        `xorm:"NOT NULL DEFAULT 0"`
	// StepsSeq, StepsDone and StepsFailed keep the checklist block's writes as a task's pull_lines_* keep its lines
	StepsSeq    int64 `xorm:"NOT NULL DEFAULT 0"`
	StepsDone   int64 `xorm:"NOT NULL DEFAULT 0"`
	StepsFailed bool  `xorm:"NOT NULL DEFAULT false"`
	// UnmadeDeleted, UnmadeClosed and UnmadeProject record Make it single as it goes, for its epic.unmade
	UnmadeDeleted []int64            `xorm:"JSON TEXT"`
	UnmadeClosed  []int64            `xorm:"JSON TEXT"`
	UnmadeProject bool               `xorm:"NOT NULL DEFAULT false"` // the project was deleted
	CreatedUnix   timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix   timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentEpic) TableName() string { return "anorak_agent_epic" }

// AgentEpicStep is one step of an epic: its number, from 1, and its issue, 0 until made.
type AgentEpicStep struct {
	ID      int64 `xorm:"pk autoincr"`
	EpicID  int64 `xorm:"UNIQUE(epic_number) NOT NULL"`
	Number  int   `xorm:"UNIQUE(epic_number) NOT NULL"`
	IssueID int64 `xorm:"INDEX NOT NULL DEFAULT 0"`
}

func (*AgentEpicStep) TableName() string { return "anorak_agent_epic_step" }

func init() {
	db.RegisterModel(new(AgentEpic))
	db.RegisterModel(new(AgentEpicStep))
}

// EpicMakerKey keys the epic a task makes, so it never reserves two.
func EpicMakerKey(taskID int64) string { return "task:" + strconv.FormatInt(taskID, 10) }

// GetTaskEpic finds the epic a task made or is making.
func GetTaskEpic(ctx context.Context, taskID int64) (*AgentEpic, bool, error) {
	return db.Get[AgentEpic](ctx, builder.Eq{"maker_key": EpicMakerKey(taskID)})
}

// liveEpic leaves out the epics made single again.
var liveEpic = builder.Neq{"state": EpicSingle}

// GetIssueEpic finds the epic an issue is, or is being made single from.
func GetIssueEpic(ctx context.Context, issueID int64) (*AgentEpic, bool, error) {
	if issueID <= 0 {
		return nil, false, nil
	}
	return db.Get[AgentEpic](ctx, builder.Eq{"issue_id": issueID}.And(liveEpic))
}

// GetIssueSingleEpic finds the latest epic an issue was until it was made single again.
func GetIssueSingleEpic(ctx context.Context, issueID int64) (*AgentEpic, bool, error) {
	var epics []*AgentEpic
	if err := db.GetEngine(ctx).Where(builder.Eq{"issue_id": issueID, "state": EpicSingle}).OrderBy("id DESC").Limit(1).Find(&epics); err != nil || len(epics) == 0 {
		return nil, false, err
	}
	return epics[0], true, nil
}

// GetAgentEpic finds an epic by its ID.
func GetAgentEpic(ctx context.Context, id int64) (*AgentEpic, bool, error) {
	return db.Get[AgentEpic](ctx, builder.Eq{"id": id})
}

// EpicSteps are an epic's steps by number.
func EpicSteps(ctx context.Context, epicID int64) ([]*AgentEpicStep, error) {
	var steps []*AgentEpicStep
	return steps, db.GetEngine(ctx).Where("epic_id = ?", epicID).OrderBy("number").Find(&steps)
}

// GetIssueEpicStep finds the step an issue is.
func GetIssueEpicStep(ctx context.Context, issueID int64) (*AgentEpicStep, bool, error) {
	if issueID <= 0 {
		return nil, false, nil
	}
	return db.Get[AgentEpicStep](ctx, builder.Eq{"issue_id": issueID})
}

// IsEpicIssue reports whether an issue is an epic or one of an epic's steps, so it can't become another epic.
func IsEpicIssue(ctx context.Context, issueID int64) (bool, error) {
	if has, err := db.Exist[AgentEpic](ctx, builder.Eq{"issue_id": issueID}.And(liveEpic)); err != nil || has {
		return has, err
	}
	return db.Exist[AgentEpicStep](ctx, builder.Eq{"issue_id": issueID})
}

// IsStepTask reports whether a task is a step task: linked to a step issue with closes on.
func IsStepTask(ctx context.Context, taskID int64) (bool, error) {
	return db.Exist[AgentIssueLink](ctx, builder.Eq{"task_id": taskID, "closes": true, "pending_unlink": false}.
		And(builder.In("issue_id", builder.Select("issue_id").From("anorak_agent_epic_step").Where(builder.Gt{"issue_id": 0}))))
}

// EpicsWithProject are the live epics with a project, for the pass that forgets projects and columns deleted by hand.
func EpicsWithProject(ctx context.Context) ([]*AgentEpic, error) {
	var epics []*AgentEpic
	return epics, db.GetEngine(ctx).Where(builder.Gt{"project_id": 0}.And(liveEpic)).OrderBy("id").Find(&epics)
}

// MakingEpics are the epics still being made, oldest first.
func MakingEpics(ctx context.Context) ([]*AgentEpic, error) {
	var epics []*AgentEpic
	return epics, db.GetEngine(ctx).Where("state = ?", EpicMaking).OrderBy("id").Find(&epics)
}

// EpicsWithChecklistDue are the made epics whose checklist block waits for a write.
func EpicsWithChecklistDue(ctx context.Context) ([]*AgentEpic, error) {
	var epics []*AgentEpic
	return epics, db.GetEngine(ctx).Where(builder.In("state", EpicReady, EpicIncomplete).And(builder.Expr("steps_seq > steps_done").Or(builder.Eq{"steps_failed": true}))).
		OrderBy("id").Find(&epics)
}

// UpdateAgentEpicCols writes the named columns of an epic's row.
func UpdateAgentEpicCols(ctx context.Context, e *AgentEpic, cols ...string) error {
	_, err := db.GetEngine(ctx).ID(e.ID).Cols(cols...).Update(e)
	return err
}

// DeleteAgentEpic removes an epic's rows, as when it is made single or its issue is deleted.
func DeleteAgentEpic(ctx context.Context, epicID int64) error {
	if _, err := db.GetEngine(ctx).Where("epic_id = ?", epicID).Delete(new(AgentEpicStep)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).ID(epicID).Delete(new(AgentEpic))
	return err
}

// deleteAgentEpics removes the epics cond selects with their steps.
func deleteAgentEpics(ctx context.Context, cond builder.Cond) error {
	if _, err := db.GetEngine(ctx).Where(builder.In("epic_id", builder.Select("id").From("anorak_agent_epic").Where(cond))).Delete(new(AgentEpicStep)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where(cond).Delete(new(AgentEpic))
	return err
}

// moveAgentEpicsToOwner moves a transferred repo's epics to its new owner, in the transfer's transaction: an epic's
// project in the repo moves with it, while one of the old owner's stays theirs, the epic's issues taken off it, and the
// epic forgets it.
func moveAgentEpicsToOwner(ctx context.Context, repoID, ownerID int64) error {
	var epics []*AgentEpic
	if err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}.And(liveEpic)).Find(&epics); err != nil {
		return err
	}
	for _, e := range epics {
		e.OwnerID = ownerID
		cols := []string{"owner_id"}
		if e.ProjectID > 0 {
			ownerLevel, err := db.GetEngine(ctx).Table("project").Where(builder.Eq{"id": e.ProjectID, "repo_id": 0}).Exist()
			if err != nil {
				return err
			}
			if ownerLevel {
				var issues []int64
				if err := db.GetEngine(ctx).Table(new(AgentEpicStep)).Where("epic_id = ?", e.ID).Cols("issue_id").Find(&issues); err != nil {
					return err
				}
				sql, args, err := builder.Delete(builder.Eq{"project_id": e.ProjectID}.And(builder.In("issue_id", append(issues, e.IssueID)))).From("project_issue").ToSQL()
				if err != nil {
					return err
				}
				if _, err := db.Exec(ctx, append([]any{sql}, args...)...); err != nil {
					return err
				}
				e.ProjectID, e.ColTodo, e.ColDoing, e.ColDone = 0, 0, 0, 0
				cols = append(cols, "project_id", "col_todo", "col_doing", "col_done")
			}
		}
		if err := UpdateAgentEpicCols(ctx, e, cols...); err != nil {
			return err
		}
	}
	return nil
}
