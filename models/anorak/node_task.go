// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// NodeTask is the reservation of an agent node's task, one per Actions task: who it runs as, until when and what its
// MCP tools are, fixed when it's first reserved, and the agent task once created (0 until then).
type NodeTask struct {
	ID             int64               `xorm:"pk autoincr"`
	ActionsTaskID  int64               `xorm:"UNIQUE NOT NULL"`
	RepoID         int64               `xorm:"INDEX NOT NULL"` // the run's code repo, which holds the agent task
	ActorID        int64               `xorm:"NOT NULL"`
	DeadlineUnix   timeutil.TimeStamp  `xorm:"NOT NULL"`
	AgentTaskIndex int64               `xorm:"NOT NULL DEFAULT 0"`
	MCPTools       []agent.NodeMCPTool `xorm:"JSON LONGTEXT"`                   // the node's MCP tools as their servers described them, before its task starts
	RunContext     string              `xorm:"LONGTEXT"`                        // the run as its prompt gives it, read once so every attempt sends the same task
	Done           bool                `xorm:"INDEX NOT NULL DEFAULT false"`    // the executor saw the agent task end, or stopped it
	ConnFailed     string              `xorm:"TEXT"`                            // a lease call found the person's MCP connection missing or broken: the node fails with this
	ConnAttempt    string              `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"` // the lease attempt ConnFailed is for
	ConnGen        int64               `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix    timeutil.TimeStamp  `xorm:"created"`
}

func (*NodeTask) TableName() string {
	return "anorak_node_task"
}

func init() {
	db.RegisterModel(new(NodeTask))
}

// GetNodeTask returns the Actions task's reservation, nil without one.
func GetNodeTask(ctx context.Context, actionsTaskID int64) (*NodeTask, error) {
	t := &NodeTask{}
	has, err := db.GetEngine(ctx).Where("actions_task_id = ?", actionsTaskID).Get(t)
	if err != nil || !has {
		return nil, err
	}
	return t, nil
}

// GetNodeTaskByAgentTask returns the reservation that created the repo's agent task at index, nil without one.
func GetNodeTaskByAgentTask(ctx context.Context, repoID, index int64) (*NodeTask, error) {
	t := &NodeTask{}
	has, err := db.GetEngine(ctx).Where("repo_id = ? AND agent_task_index = ?", repoID, index).Get(t)
	if err != nil || !has {
		return nil, err
	}
	return t, nil
}

// ReserveNodeTask inserts t, or returns the reservation its Actions task already has.
func ReserveNodeTask(ctx context.Context, t *NodeTask) (*NodeTask, error) {
	if old, err := GetNodeTask(ctx, t.ActionsTaskID); err != nil || old != nil {
		return old, err
	}
	if err := db.Insert(ctx, t); err != nil {
		if old, getErr := GetNodeTask(ctx, t.ActionsTaskID); getErr == nil && old != nil { // another reserved it meanwhile
			return old, nil
		}
		return nil, err
	}
	return t, nil
}

// SetNodeTaskIndex records the agent task the reservation created.
func SetNodeTaskIndex(ctx context.Context, id, index int64) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("agent_task_index").Update(&NodeTask{AgentTaskIndex: index})
	return err
}

// SetNodeTaskConnFailed records why the node fails once its turn ends, for the lease attempt and generation of the
// agent task's lease, only while that attempt still holds it. false when it moved on.
func SetNodeTaskConnFailed(ctx context.Context, id, agentTaskID int64, attemptID string, gen int64, msg string) (bool, error) {
	held := builder.Exists(builder.Select("id").From("anorak_agent_lease").Where(builder.Eq{"task_id": agentTaskID, "attempt_id": attemptID, "gen": gen}))
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "done": false}.And(held)).Cols("conn_failed", "conn_attempt", "conn_gen").
		Update(&NodeTask{ConnFailed: msg, ConnAttempt: attemptID, ConnGen: gen})
	return n == 1, err
}

func SetNodeTaskDone(ctx context.Context, id int64) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("done").Update(&NodeTask{Done: true})
	return err
}

// NodeTasksLeftRunning lists the reservations whose agent task may still run although their Actions task ended, as
// when Anorak was down while a cleaner stopped it.
func NodeTasksLeftRunning(ctx context.Context) ([]*NodeTask, error) {
	ended := builder.Select("id").From("action_task").Where(builder.In("status", actions_model.StatusSuccess, actions_model.StatusFailure, actions_model.StatusCancelled, actions_model.StatusSkipped))
	tasks := make([]*NodeTask, 0, 4)
	return tasks, db.GetEngine(ctx).Where(builder.Eq{"done": false}.And(builder.In("actions_task_id", ended))).Find(&tasks)
}
