// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentHostRetirement is where a retiring host's inventory stands: the pages it sent, whether the last came, and how
// many of its records are resolved. Its row is the fence every change to the retirement updates first.
type AgentHostRetirement struct {
	ID           int64  `xorm:"pk autoincr"`
	HostID       int64  `xorm:"UNIQUE NOT NULL"`
	RetirementID string `xorm:"VARCHAR(36) UNIQUE NOT NULL"`
	NextPage     int    `xorm:"NOT NULL DEFAULT 0"`
	Complete     bool   `xorm:"NOT NULL DEFAULT false"`
	Records      int    `xorm:"NOT NULL DEFAULT 0"`
	Resolved     int    `xorm:"NOT NULL DEFAULT 0"`
	Fence        int64  `xorm:"NOT NULL DEFAULT 0"`
}

func (*AgentHostRetirement) TableName() string { return "anorak_agent_host_retirement" }

// AgentHostRetirementPage is one page a retiring host sent, kept by its digest so a retry is told from a change.
type AgentHostRetirementPage struct {
	ID           int64  `xorm:"pk autoincr"`
	RetirementID string `xorm:"VARCHAR(36) UNIQUE(page) NOT NULL"`
	Page         int    `xorm:"UNIQUE(page) NOT NULL"`
	Digest       string `xorm:"VARCHAR(64) NOT NULL"`
	Terminal     bool   `xorm:"NOT NULL DEFAULT false"`
}

func (*AgentHostRetirementPage) TableName() string { return "anorak_agent_host_retirement_page" }

// AgentHostRetirementRecord is one record of a retiring host's inventory, by its full identity, and the removal that
// resolved it.
type AgentHostRetirementRecord struct {
	ID           int64                    `xorm:"pk autoincr"`
	RetirementID string                   `xorm:"VARCHAR(36) UNIQUE(identity) NOT NULL"`
	IdentityKey  string                   `xorm:"VARCHAR(64) UNIQUE(identity) NOT NULL"` // SHA-256 of the identity's JSON
	SubjectKey   string                   `xorm:"VARCHAR(64) INDEX NOT NULL DEFAULT ''"` // the same without its quarantine: what a save is of
	Page         int                      `xorm:"NOT NULL"`
	Entry        *agent.InventoryEntry    `xorm:"JSON TEXT"`
	Removal      *agent.RetirementRemoval `xorm:"JSON TEXT"`
	ResolvedUnix timeutil.TimeStamp       `xorm:"NOT NULL DEFAULT 0"`
	// Observed is the record as the host's heartbeats last reported it, its blocker included, since Entry stays as it
	// was registered
	Observed     *agent.InventoryEntry `xorm:"JSON TEXT"`
	ObservedUnix timeutil.TimeStamp    `xorm:"NOT NULL DEFAULT 0"`
}

func (*AgentHostRetirementRecord) TableName() string { return "anorak_agent_host_retirement_record" }

func init() {
	db.RegisterModel(new(AgentHostRetirement))
	db.RegisterModel(new(AgentHostRetirementPage))
	db.RegisterModel(new(AgentHostRetirementRecord))
}

// AgentHostRetirementResolved reports whether the host's retirement already resolved a record of that subject, the
// workspace or any quarantine of it: nothing may start for it any more, such as a save a late heartbeat asks for.
func AgentHostRetirementResolved(ctx context.Context, hostID int64, subjectKey string) (bool, error) {
	return db.GetEngine(ctx).Table("anorak_agent_host_retirement_record").
		Join("INNER", "anorak_agent_host_retirement", "anorak_agent_host_retirement.retirement_id = anorak_agent_host_retirement_record.retirement_id").
		Where("anorak_agent_host_retirement.host_id = ? AND anorak_agent_host_retirement_record.subject_key = ? AND anorak_agent_host_retirement_record.resolved_unix > 0", hostID, subjectKey).
		Exist()
}

// ObserveAgentHostRetirement keeps what a retiring host's heartbeat reports of the records its retirement registered and
// hasn't resolved. A record it leaves out is never resolved by that.
func ObserveAgentHostRetirement(ctx context.Context, hostID int64, entries []agent.InventoryEntry) error {
	r, has, err := db.Get[AgentHostRetirement](ctx, builder.Eq{"host_id": hostID})
	if err != nil || !has {
		return err
	}
	now := timeutil.TimeStampNow()
	for i := range entries {
		e := entries[i]
		if _, err := db.GetEngine(ctx).Where("retirement_id = ? AND identity_key = ? AND resolved_unix = 0", r.RetirementID, e.Identity().Key()).
			Cols("observed", "observed_unix").Update(&AgentHostRetirementRecord{Observed: &e, ObservedUnix: now}); err != nil {
			return err
		}
	}
	return nil
}

// FindUnresolvedAgentHostRetirementRecords lists a page of the records a retirement hasn't resolved, in the order they
// were registered, with how many there are.
func FindUnresolvedAgentHostRetirementRecords(ctx context.Context, retirementID string, opts db.ListOptions) ([]*AgentHostRetirementRecord, int64, error) {
	return db.FindAndCount[AgentHostRetirementRecord](ctx, unresolvedRecords{retirementID: retirementID, ListOptions: opts})
}

type unresolvedRecords struct {
	db.ListOptions
	retirementID string
}

func (o unresolvedRecords) ToConds() builder.Cond {
	return builder.Eq{"retirement_id": o.retirementID, "resolved_unix": 0}
}

func (o unresolvedRecords) ToOrders() string { return "id" }
