// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentPlanLimit is a person's plan limit window on an engine on a host, as the engine's program last said it there:
// metadata only. A window stays until its host goes, stops mapping the person, or finds them signed out; a report
// that leaves it out changes nothing.
type AgentPlanLimit struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"UNIQUE(owner_runner_engine_window) NOT NULL"`
	RunnerID    int64              `xorm:"UNIQUE(owner_runner_engine_window) INDEX NOT NULL"`
	Engine      string             `xorm:"VARCHAR(32) UNIQUE(owner_runner_engine_window) NOT NULL"`
	Name        string             `xorm:"VARCHAR(64) UNIQUE(owner_runner_engine_window) NOT NULL"` // the window's name
	Label       string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	UsedPercent int                `xorm:"NOT NULL DEFAULT 0"`
	Minutes     int                `xorm:"NOT NULL DEFAULT 0"`
	ResetsUnix  timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	Limited     bool               `xorm:"NOT NULL DEFAULT false"` // this window is at its limit
	// PlanLimited is the engine saying, at its last report, that the plan refuses work now.
	PlanLimited bool               `xorm:"NOT NULL DEFAULT false"`
	CheckedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
}

func (*AgentPlanLimit) TableName() string { return "anorak_agent_plan_limit" }

func init() {
	db.RegisterModel(new(AgentPlanLimit))
}

// SetAgentPlanLimits keeps a host's report of a person's plan limits on an engine: each window it names replaces that
// window when it was read later than the one kept, and the others stay. now dates the report's ages.
func SetAgentPlanLimits(ctx context.Context, ownerID, runnerID int64, r agent.LimitReport, now timeutil.TimeStamp) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		var had []*AgentPlanLimit
		if err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID, "runner_id": runnerID, "engine": r.Engine}).Find(&had); err != nil {
			return err
		}
		byName := make(map[string]*AgentPlanLimit, len(had))
		for _, l := range had {
			byName[l.Name] = l
		}
		for _, w := range r.Windows {
			row := &AgentPlanLimit{
				OwnerID: ownerID, RunnerID: runnerID, Engine: r.Engine, Name: w.Name, Label: w.Label, UsedPercent: w.UsedPercent, Minutes: w.Minutes,
				ResetsUnix: timeutil.TimeStamp(w.Resets), Limited: w.Limited, PlanLimited: r.Limited, CheckedUnix: now - timeutil.TimeStamp(w.Age),
			}
			old := byName[w.Name]
			switch {
			case old == nil:
				if _, err := db.GetEngine(ctx).Insert(row); err != nil {
					return err
				}
			// a report sent again with each heartbeat dates the same read within a second: only a newer read is written
			case row.CheckedUnix > old.CheckedUnix+1 || row.CheckedUnix >= old.CheckedUnix && !sameWindow(row, old):
				row.ID = old.ID
				if _, err := db.GetEngine(ctx).ID(old.ID).AllCols().Update(row); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func sameWindow(a, b *AgentPlanLimit) bool {
	return a.Label == b.Label && a.UsedPercent == b.UsedPercent && a.Minutes == b.Minutes && a.ResetsUnix == b.ResetsUnix && a.Limited == b.Limited && a.PlanLimited == b.PlanLimited
}

// DeleteAgentPlanLimits forgets a person's plan limits on an engine on a host, as at a sign-out.
func DeleteAgentPlanLimits(ctx context.Context, ownerID, runnerID int64, engine string) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID, "runner_id": runnerID, "engine": engine}).Delete(new(AgentPlanLimit))
	return err
}

// AgentPlanLimits are a person's plan limit windows on the hosts given where they are signed in on a plan now, so a
// window a report wrote as its sign-out or unmapping went through is never shown.
func AgentPlanLimits(ctx context.Context, ownerID int64, runnerIDs []int64) ([]*AgentPlanLimit, error) {
	var rows []*AgentPlanLimit
	if len(runnerIDs) == 0 {
		return rows, nil
	}
	signedIn := builder.Exists(builder.Select("1").From("anorak_agent_connection").Where(builder.Expr(
		"anorak_agent_connection.owner_id = anorak_agent_plan_limit.owner_id AND anorak_agent_connection.runner_id = anorak_agent_plan_limit.runner_id AND anorak_agent_connection.engine = anorak_agent_plan_limit.engine",
	).And(builder.Eq{"anorak_agent_connection.model_server_id": 0, "anorak_agent_connection.status": ConnectionConnected, "anorak_agent_connection.login": agent.LoginSubscription})))
	return rows, db.GetEngine(ctx).Where(builder.Eq{"anorak_agent_plan_limit.owner_id": ownerID}.And(builder.In("anorak_agent_plan_limit.runner_id", runnerIDs), signedIn)).
		OrderBy("runner_id, engine, name").Find(&rows)
}
