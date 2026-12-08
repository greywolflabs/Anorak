// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

type MCPJobState int

const (
	MCPJobQueued  MCPJobState = iota
	MCPJobClaimed             // a host holds it and may start the program
	MCPJobGo                  // the host was told to call the tool
	MCPJobDone
)

// MCPJob is one start of a program MCP server on an agent host, for a tool node's call or to list its tools for an agent
// node or the editor. It holds no secret but the node's with:,
// encrypted, until it is done. Operational state: a job lives as long as its node or editor request waits on it.
type MCPJob struct {
	ID            int64       `xorm:"pk autoincr"`
	ActionsTaskID int64       `xorm:"INDEX NOT NULL"`                 // 0 for the editor's
	Op            string      `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"` // agent.MCPJobOp
	Editor        bool        `xorm:"NOT NULL DEFAULT false"`         // the editor's list, with the code repo's secrets, for ActorID viewing it
	Tools         string      `xorm:"TEXT"`                           // op list: the bare names wanted as JSON, all when empty
	RunnerID      int64       `xorm:"INDEX(host_state) NOT NULL"`     // the code repo's agent host when it was queued, the only one that may claim it
	State         MCPJobState `xorm:"INDEX(host_state) NOT NULL DEFAULT 0"`
	RepoID        int64       `xorm:"NOT NULL"` // the run's code repo
	ActorID       int64       `xorm:"NOT NULL"` // the node's Run as person, or the editor's viewer
	CIRepoID      int64       `xorm:"NOT NULL"`
	Server        string      `xorm:"VARCHAR(255) NOT NULL"`
	Digest        string      `xorm:"VARCHAR(64) NOT NULL"`  // of the program at the run's CI commit, which the actor's allowance must match
	Program       string      `xorm:"TEXT NOT NULL"`         // command, args and env as written, as JSON
	Tool          string      `xorm:"VARCHAR(255) NOT NULL"` // server.tool
	Inputs        string      `xorm:"LONGTEXT"`              // the node's with:, encrypted, cleared once done
	// ClaimGen counts claims; a host's call names the one it holds, until ClaimedUntil (unix ms)
	ClaimGen     int64              `xorm:"NOT NULL DEFAULT 0"`
	ClaimedUntil int64              `xorm:"NOT NULL DEFAULT 0"`
	QueuedUntil  int64              `xorm:"NOT NULL DEFAULT 0"` // unix ms; unclaimed by then, the node fails
	Requeued     int                `xorm:"NOT NULL DEFAULT 0"`
	IsWrite      bool               `xorm:"NOT NULL DEFAULT false"` // set with go: the tool may change something
	Result       string             `xorm:"LONGTEXT"`               // once done: the node's outcome as JSON, masked
	CreatedUnix  timeutil.TimeStamp `xorm:"created"`
}

func (*MCPJob) TableName() string { return "anorak_mcp_job" }

func init() {
	db.RegisterModel(new(MCPJob))
}

// DeleteMCPJobsOfEndedTasks drops the jobs whose Actions task ended, or is gone, and the editor's older than its
// request could wait, which deletes its own when it ends.
func DeleteMCPJobsOfEndedTasks(ctx context.Context) error {
	live := builder.Select("id").From("action_task").Where(builder.NotIn("status", actions_model.StatusSuccess, actions_model.StatusFailure, actions_model.StatusCancelled, actions_model.StatusSkipped))
	if _, err := db.GetEngine(ctx).Where(builder.Eq{"editor": false}.And(builder.NotIn("actions_task_id", live))).Delete(new(MCPJob)); err != nil {
		return err
	}
	stale := timeutil.TimeStampNow().Add(-10 * 60)
	_, err := db.GetEngine(ctx).Where(builder.Eq{"editor": true}.And(builder.Lt{"created_unix": stale})).Delete(new(MCPJob))
	return err
}
