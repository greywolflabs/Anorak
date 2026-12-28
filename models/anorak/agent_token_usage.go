// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"

	"xorm.io/builder"
)

// AgentTokenUsage is what one finished turn used, by the engine's count, kept for the person whose sign-in ran it. It
// outlives its task and repo, so their tokens stay in the person's totals.
type AgentTokenUsage struct {
	ID              int64  `xorm:"pk autoincr"`
	TurnID          string `xorm:"VARCHAR(36) UNIQUE NOT NULL"`
	UserID          int64  `xorm:"INDEX(user_ended) NOT NULL"` // the turn's credential owner
	EndedUnix       int64  `xorm:"INDEX(user_ended) NOT NULL"`
	RepoID          int64  `xorm:"INDEX NOT NULL"`
	TaskID          int64  `xorm:"NOT NULL"`
	Engine          string `xorm:"VARCHAR(32) NOT NULL"`
	Model           string `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"` // empty when the engine didn't say
	InputTokens     int64  `xorm:"NOT NULL DEFAULT 0"`               // cache writes included, as the claims count them
	OutputTokens    int64  `xorm:"NOT NULL DEFAULT 0"`
	CacheReadTokens int64  `xorm:"NOT NULL DEFAULT 0"`
	SubAgentTokens  int64  `xorm:"NOT NULL DEFAULT 0"` // sub-agents the engine's turn total leaves out, unsplit
}

func (*AgentTokenUsage) TableName() string { return "anorak_agent_token_usage" }

func init() {
	db.RegisterModel(new(AgentTokenUsage))
}

// HasAgentTokenUsage is whether the turn has its usage row.
func HasAgentTokenUsage(ctx context.Context, turnID string) (bool, error) {
	return db.GetEngine(ctx).Where("turn_id = ?", turnID).Exist(new(AgentTokenUsage))
}

// SetAgentTokenUsage writes a turn's usage row, replacing the one it had. The caller holds its task's row lock.
func SetAgentTokenUsage(ctx context.Context, row *AgentTokenUsage) error {
	has, err := HasAgentTokenUsage(ctx, row.TurnID)
	if err != nil {
		return err
	}
	if !has {
		return db.Insert(ctx, row)
	}
	_, err = db.GetEngine(ctx).Where("turn_id = ?", row.TurnID).AllCols().Omit("id").Update(row)
	return err
}

// SumAgentTokenUsageSubAgents sets a turn's sub-agent tokens to its sub-agents' sum now, when it has a usage row and
// ran on one of engines.
func SumAgentTokenUsageSubAgents(ctx context.Context, taskID int64, turnID string, engines []string) error {
	sum := builder.Select("COALESCE(SUM(tokens), 0)").From("anorak_agent_sub_agent").Where(builder.Eq{"task_id": taskID, "turn_id": turnID})
	_, err := db.GetEngine(ctx).Table(new(AgentTokenUsage)).Where(builder.Eq{"turn_id": turnID}.And(builder.In("engine", engines))).
		SetExpr("sub_agent_tokens", sum).Update(map[string]any{})
	return err
}

// AgentTokenUsageBetween are a person's usage rows of turns that ended in [from, to).
func AgentTokenUsageBetween(ctx context.Context, userID, from, to int64) ([]*AgentTokenUsage, error) {
	var rows []*AgentTokenUsage
	return rows, db.GetEngine(ctx).Where(builder.Eq{"user_id": userID}.And(builder.Gte{"ended_unix": from}, builder.Lt{"ended_unix": to})).
		Cols("ended_unix", "task_id", "engine", "model", "input_tokens", "output_tokens", "cache_read_tokens", "sub_agent_tokens").Find(&rows)
}
