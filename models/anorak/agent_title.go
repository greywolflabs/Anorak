// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

type TitleJobState int

const (
	TitleJobPending TitleJobState = iota
	TitleJobDone
	TitleJobSkipped // not named from its instruction, or no longer
	TitleJobGaveUp
)

// AgentTitleJob is a task's title job, at most one per task, ever: an agent host names the task from its first
// instruction while it still has FromTitle. Operational state, never rebuilt from the journal.
type AgentTitleJob struct {
	ID        int64         `xorm:"pk autoincr"`
	OwnerID   int64         `xorm:"INDEX NOT NULL"`
	RepoID    int64         `xorm:"INDEX NOT NULL"`
	TaskID    int64         `xorm:"UNIQUE NOT NULL"`
	FromTitle string        `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	State     TitleJobState `xorm:"INDEX(state_claim) NOT NULL DEFAULT 0"`
	Tries     int           `xorm:"NOT NULL DEFAULT 0"` // reported errors and lapsed claims
	// RunnerID holds the claim until ClaimedUntil (unix ms), under generation ClaimGen, which its result names
	RunnerID     int64              `xorm:"NOT NULL DEFAULT 0"`
	ClaimedUntil int64              `xorm:"INDEX(state_claim) NOT NULL DEFAULT 0"`
	ClaimGen     int64              `xorm:"NOT NULL DEFAULT 0"`
	Legacy       bool               `xorm:"NOT NULL DEFAULT false"` // a task from before auto_title, still named after its instruction
	HoldUntil    int64              `xorm:"NOT NULL DEFAULT 0"`     // unix ms; the agent's own title waits for the job until then
	AgentTitle   string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	CreatedUnix  timeutil.TimeStamp `xorm:"created"`
}

func (*AgentTitleJob) TableName() string { return "anorak_agent_title_job" }

func init() {
	db.RegisterModel(new(AgentTitleJob))
}
