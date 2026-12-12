// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentProfile is one of a person's agents: a named engine, model and effort with their own instructions
//.
type AgentProfile struct {
	ID                int64              `xorm:"pk autoincr"`
	OwnerID           int64              `xorm:"UNIQUE(owner_name) INDEX NOT NULL"`
	Name              string             `xorm:"VARCHAR(128) NOT NULL"`
	LowerName         string             `xorm:"VARCHAR(128) UNIQUE(owner_name) NOT NULL"` // names are unique per person, whatever their case
	Engine            string             `xorm:"VARCHAR(64) NOT NULL"`
	Model             string             `xorm:"VARCHAR(128) NOT NULL DEFAULT ''"`
	Effort            string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	ModelServer       string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // a model server's name on the task's host, empty for the sign-in
	ModelServerSource string             `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`  // own or admin, set with ModelServer
	Instructions      string             `xorm:"TEXT NOT NULL"`
	CreatedUnix       timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix       timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentProfile) TableName() string {
	return "anorak_agent_profile"
}

func init() {
	db.RegisterModel(new(AgentProfile))
}

// GetAgentProfile returns the person's agent, nil when they have none with that ID.
func GetAgentProfile(ctx context.Context, ownerID, id int64) (*AgentProfile, error) {
	p := &AgentProfile{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID, "id": id}).Get(p)
	if err != nil || !has {
		return nil, err
	}
	return p, nil
}

// ListAgentProfiles lists the person's agents, oldest first.
func ListAgentProfiles(ctx context.Context, ownerID int64) ([]*AgentProfile, error) {
	list := make([]*AgentProfile, 0, 8)
	return list, db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID}).Asc("id").Find(&list)
}

// CountAgentProfiles counts the person's agents.
func CountAgentProfiles(ctx context.Context, ownerID int64) (int64, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID}).Count(new(AgentProfile))
}

// AgentProfileNameTaken reports whether the person has another agent with the name, whatever its case.
func AgentProfileNameTaken(ctx context.Context, ownerID int64, lowerName string, exceptID int64) (bool, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID, "lower_name": lowerName}.And(builder.Neq{"id": exceptID})).Exist(new(AgentProfile))
}

// InsertAgentProfile adds the agent.
func InsertAgentProfile(ctx context.Context, p *AgentProfile) error {
	return db.Insert(ctx, p)
}

// UpdateAgentProfile saves every field of the agent but its owner.
func UpdateAgentProfile(ctx context.Context, p *AgentProfile) error {
	_, err := db.GetEngine(ctx).ID(p.ID).Where(builder.Eq{"owner_id": p.OwnerID}).
		Cols("name", "lower_name", "engine", "model", "effort", "model_server", "model_server_source", "instructions").Update(p)
	return err
}

// DeleteAgentProfile deletes the person's agent.
func DeleteAgentProfile(ctx context.Context, ownerID, id int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID, "id": id}).Delete(new(AgentProfile))
	return err
}
