// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
)

// Sub-agent states. Unanswered is worked out: its turn or attempt ended before a result came, which a later result of
// the turn still replaces. Launched is an ok result that was only its launch in the background, on an engine that
// doesn't say when it ends.
const (
	SubAgentRunning    = "running"
	SubAgentOK         = "ok"
	SubAgentError      = "error"
	SubAgentDenied     = "denied"
	SubAgentUnanswered = "unanswered"
	SubAgentLaunched   = "launched"
)

// MaxSubAgentStep bounds a sub-agent's latest step title, in characters.
const MaxSubAgentStep = 200

// AgentSubAgent is one sub-agent of a task, named by the seq of the tool.call that started it: what one pass over the
// task's journal in seq order gives, whatever batches the events came in.
type AgentSubAgent struct {
	ID        int64  `xorm:"pk autoincr"`
	OwnerID   int64  `xorm:"INDEX NOT NULL"`
	RepoID    int64  `xorm:"INDEX NOT NULL"`
	TaskID    int64  `xorm:"UNIQUE(task_seq) INDEX(task_turn) NOT NULL"`
	Seq       int64  `xorm:"UNIQUE(task_seq) NOT NULL"`
	TurnID    string `xorm:"VARCHAR(36) INDEX(task_turn) NOT NULL"`
	AttemptID string `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"`
	// CallID is looked up only inside its turn. It and the names below are as the journal keeps them, redacted, so of
	// any length.
	CallID string `xorm:"TEXT NOT NULL"`
	// ParentSeq is the sub-agent that started it, 0 for the main agent.
	ParentSeq    int64  `xorm:"NOT NULL DEFAULT 0"`
	Depth        int    `xorm:"NOT NULL DEFAULT 0"`
	Name         string `xorm:"TEXT"` // empty when the turn's budget left it out
	Type         string `xorm:"TEXT"`
	Engine       string `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	ModelAsked   string `xorm:"TEXT"`
	EffortAsked  string `xorm:"TEXT"`
	Background   bool   `xorm:"NOT NULL DEFAULT false"`
	Model        string `xorm:"TEXT"` // from the result, the engine's claim
	Tokens       int64  `xorm:"NOT NULL DEFAULT 0"`
	DurationMS   int64  `xorm:"NOT NULL DEFAULT 0"`
	StepsClaimed int64  `xorm:"NOT NULL DEFAULT 0"`
	Status       string `xorm:"VARCHAR(16) NOT NULL"`
	ResultSeq    int64  `xorm:"NOT NULL DEFAULT 0"`
	StartedUnix  int64  `xorm:"NOT NULL DEFAULT 0"`
	EndedUnix    int64  `xorm:"NOT NULL DEFAULT 0"`
	// the tool calls under it, also under the sub-agents it started, and those of them whose result failed or was denied
	Steps       int64  `xorm:"NOT NULL DEFAULT 0"`
	FailedSteps int64  `xorm:"NOT NULL DEFAULT 0"`
	LastStep    string `xorm:"TEXT"`
	// OpenSteps are the call IDs of its own steps with no result yet, which tell whose step a result is
	OpenSteps []string `xorm:"JSON TEXT"`
}

func (*AgentSubAgent) TableName() string { return "anorak_agent_sub_agent" }

func init() {
	db.RegisterModel(new(AgentSubAgent))
}

// AgentSubAgentsOfTurn are a turn's sub-agents in the order they started.
func AgentSubAgentsOfTurn(ctx context.Context, taskID int64, turnID string) ([]*AgentSubAgent, error) {
	var rows []*AgentSubAgent
	return rows, db.GetEngine(ctx).Where("task_id = ? AND turn_id = ?", taskID, turnID).OrderBy("seq").Find(&rows)
}

// AgentSubAgentsOfTask are a task's sub-agents in the order they started.
func AgentSubAgentsOfTask(ctx context.Context, taskID int64) ([]*AgentSubAgent, error) {
	var rows []*AgentSubAgent
	return rows, db.GetEngine(ctx).Where("task_id = ?", taskID).OrderBy("seq").Find(&rows)
}
