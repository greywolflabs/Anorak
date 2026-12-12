// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// ACPAgent is an agent from the ACP list a site admin allowed:
// its pin, which hosts install and run, and the newest version the list showed since, for the Update notice.
type ACPAgent struct {
	ID          int64              `xorm:"pk autoincr"`
	AgentID     string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"`
	Pin         agent.ACPAgent     `xorm:"JSON LONGTEXT"`
	Revision    int64              `xorm:"NOT NULL DEFAULT 0"` // the pin's, which changes are fenced on
	ListVersion string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	AddedBy     int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*ACPAgent) TableName() string { return "anorak_acp_agent" }

// ACPCheckPurpose is what an ACP agent check is for.
type ACPCheckPurpose string

const (
	ACPCheckAdd    ACPCheckPurpose = "add"
	ACPCheckUpdate ACPCheckPurpose = "update"
)

// ACPAgentCheck is a check of a candidate pin one host runs as the admin who asked, before the admin allows it or
// updates to it: download, checksum, start, and an ACP hello. Its result applies only to the candidate it checked, and
// an update's only while the pin is still at BaseRevision.
type ACPAgentCheck struct {
	ID           int64                 `xorm:"pk autoincr"`
	AgentID      string                `xorm:"VARCHAR(64) INDEX NOT NULL"`
	Purpose      ACPCheckPurpose       `xorm:"VARCHAR(16) NOT NULL"`
	BaseRevision int64                 `xorm:"NOT NULL DEFAULT 0"`
	Candidate    agent.ACPAgent        `xorm:"JSON LONGTEXT"`
	RunnerID     int64                 `xorm:"INDEX NOT NULL"`
	Person       int64                 `xorm:"NOT NULL"` // whose OS user runs it: the admin who asked
	State        ModelServerCheckState `xorm:"VARCHAR(16) INDEX NOT NULL"`
	ClaimGen     int64                 `xorm:"NOT NULL DEFAULT 0"`
	ExpiresUnix  timeutil.TimeStamp    `xorm:"NOT NULL DEFAULT 0"` // the pickup's end while queued, the claim's once claimed
	Result       agent.ACPCheckResult  `xorm:"JSON LONGTEXT"`      // a package agent's whole package set with it
	CreatedUnix  timeutil.TimeStamp    `xorm:"created"`
	UpdatedUnix  timeutil.TimeStamp    `xorm:"updated"`
}

func (*ACPAgentCheck) TableName() string { return "anorak_acp_agent_check" }

func init() {
	db.RegisterModel(new(ACPAgent))
	db.RegisterModel(new(ACPAgentCheck))
}

// ACPAgents are the agents admins allowed, by their list id.
func ACPAgents(ctx context.Context) ([]*ACPAgent, error) {
	var out []*ACPAgent
	return out, db.GetEngine(ctx).OrderBy("agent_id").Find(&out)
}

// ACPCheckKept is how long an ended or lapsed check stays, for the Add page that asked, and then for Allow.
const ACPCheckKept = time.Hour

// DeleteOldACPAgentChecks deletes the checks that ended or lapsed long enough ago.
func DeleteOldACPAgentChecks(ctx context.Context) error {
	old := timeutil.TimeStamp(time.Now().Add(-ACPCheckKept).Unix())
	_, err := db.GetEngine(ctx).Where(builder.Or(
		builder.Eq{"state": ModelCheckDone}.And(builder.Lt{"updated_unix": old}),
		builder.Neq{"state": ModelCheckDone}.And(builder.Lt{"expires_unix": old}),
	)).Delete(new(ACPAgentCheck))
	return err
}
