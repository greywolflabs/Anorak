// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/container"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentFolderOpening is a person's latest opening of the Terminal of their project folder in a repo, which decides
// whose app the folder's Terminal runs (docs/anorak/agents.md, "Shared project folders").
type AgentFolderOpening struct {
	ID      int64 `xorm:"pk autoincr"`
	UserID  int64 `xorm:"UNIQUE(user_repo) NOT NULL"`
	RepoID  int64 `xorm:"UNIQUE(user_repo) INDEX NOT NULL"`
	HostID  int64 `xorm:"NOT NULL"`
	TaskID  int64 `xorm:"INDEX NOT NULL DEFAULT 0"` // the task of theirs it was opened from, 0 for none
	Opening int64 `xorm:"NOT NULL"`                 // one more each time, so a run knows the openings since it was made
}

func (*AgentFolderOpening) TableName() string { return "anorak_agent_folder_opening" }

func init() {
	db.RegisterModel(new(AgentFolderOpening))
}

// NoteAgentFolderOpened records that the person opened their project folder's Terminal in the repo on the host, from
// the task, or from none (0).
func NoteAgentFolderOpened(ctx context.Context, userID, repoID, hostID, taskID int64) error {
	update := func() (int64, error) {
		return db.GetEngine(ctx).Where(builder.Eq{"user_id": userID, "repo_id": repoID}).Incr("opening").Cols("host_id", "task_id").
			Update(&AgentFolderOpening{HostID: hostID, TaskID: taskID})
	}
	if n, err := update(); err != nil || n > 0 {
		return err
	}
	err := db.Insert(ctx, &AgentFolderOpening{UserID: userID, RepoID: repoID, HostID: hostID, TaskID: taskID, Opening: 1})
	if err != nil { // another tab's first opening may have come between
		if n, again := update(); again == nil && n > 0 {
			return nil
		}
	}
	return err
}

// GetAgentFolderOpening returns the person's latest opening of their project folder's Terminal in the repo on the host,
// nil when there is none.
func GetAgentFolderOpening(ctx context.Context, userID, repoID, hostID int64) (*AgentFolderOpening, error) {
	o, has, err := db.Get[AgentFolderOpening](ctx, builder.Eq{"user_id": userID, "repo_id": repoID, "host_id": hostID})
	if err != nil || !has {
		return nil, err
	}
	return o, nil
}

// AgentFolderTurn is an attempt of a build turn in a person's project folder.
type AgentFolderTurn struct {
	TaskID      int64
	TurnID      string
	CreatedUnix timeutil.TimeStamp
	EndedUnix   int64
	Worked      bool `xorm:"-"` // its engine did something there, so the folder was the turn's
}

// Refused reports whether the turn ended before its engine did anything, as when the folder held another task's changes.
func (t *AgentFolderTurn) Refused() bool { return t.EndedUnix > 0 && !t.Worked }

// folderTurnKinds are the events that say a turn's engine did something in its folder.
var folderTurnKinds = []agent.Kind{
	agent.KindMessageAgent, agent.KindAgentThinking, agent.KindToolCall, agent.KindToolResult, agent.KindApprovalRequested,
	agent.KindCheckpoint, agent.KindContextLoaded, agent.KindTurnCompleted,
}

// folderAttempts selects the attempts of build turns in the person's project folder of the repo on the host, latest first.
func folderAttempts(ctx context.Context, hostID, repoID, personID int64) db.Session {
	return db.GetEngine(ctx).Table("anorak_agent_attempt").
		Join("INNER", "anorak_agent_turn", "anorak_agent_turn.turn_id = anorak_agent_attempt.turn_id").
		Join("INNER", "anorak_agent_task", "anorak_agent_task.id = anorak_agent_attempt.task_id").
		Join("INNER", "anorak_agent_connection", "anorak_agent_connection.id = anorak_agent_attempt.connection_id").
		Where(builder.Eq{
			"anorak_agent_attempt.runner_id": hostID, "anorak_agent_attempt.repo_id": repoID, "anorak_agent_connection.owner_id": personID,
			"anorak_agent_turn.mode": agent.PhaseBuild, "anorak_agent_task.workspace_mode": agent.WorkspaceProject, "anorak_agent_task.node_run_id": 0,
		}).OrderBy("anorak_agent_attempt.id DESC")
}

// LastTaskInAgentFolder is the task whose build turn last did something in the person's project folder, 0 for none.
func LastTaskInAgentFolder(ctx context.Context, hostID, repoID, personID int64) (int64, error) {
	var taskID int64
	_, err := folderAttempts(ctx, hostID, repoID, personID).
		And(builder.In("anorak_agent_attempt.turn_id", builder.Select("turn_id").From("anorak_agent_event").
			Where(builder.Eq{"repo_id": repoID}.And(builder.In("kind", folderTurnKinds))))).
		Select("anorak_agent_attempt.task_id").Limit(1).Get(&taskID)
	return taskID, err
}

// AgentFolderTurns are the latest attempts of build turns in the person's project folder of the repo on the host, latest
// first, at most limit.
func AgentFolderTurns(ctx context.Context, hostID, repoID, personID int64, limit int) ([]*AgentFolderTurn, error) {
	var turns []*AgentFolderTurn
	if err := folderAttempts(ctx, hostID, repoID, personID).
		Select("anorak_agent_attempt.task_id, anorak_agent_attempt.turn_id, anorak_agent_attempt.created_unix, anorak_agent_turn.ended_unix").
		Limit(limit).Find(&turns); err != nil || len(turns) == 0 {
		return nil, err
	}
	ids := make([]string, len(turns))
	for i, t := range turns {
		ids[i] = t.TurnID
	}
	var worked []string
	if err := db.GetEngine(ctx).Table(new(AgentEvent)).In("turn_id", ids).In("kind", folderTurnKinds).
		Distinct("turn_id").Find(&worked); err != nil {
		return nil, err
	}
	did := container.SetOf(worked...)
	for _, t := range turns {
		t.Worked = did.Contains(t.TurnID)
	}
	return turns, nil
}
