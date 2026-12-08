// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"

	"xorm.io/builder"
)

// RetirementWait is something a retiring host's retirement still waits for.
type RetirementWait string

const (
	WaitUpgrade   RetirementWait = "upgrade"   // the host's version can't account for what it holds
	WaitInventory RetirementWait = "inventory" // the host hasn't registered all it holds yet
	WaitRecords   RetirementWait = "records"   // records not saved or removed yet
	WaitSaves     RetirementWait = "saves"     // saves of its work not uploaded yet
	WaitTurns     RetirementWait = "turns"     // turns it ran not stopped yet
)

// AgentHostRetirementStatus is where a retiring host's retirement stands, and what it still waits for.
type AgentHostRetirementStatus struct {
	*anorak_model.AgentHostRetirement
	PendingSaves int64
	Turns        int64
	WaitingFor   []RetirementWait
}

// GetAgentHostRetirementStatus answers where a retiring host's retirement stands; an active host has none.
func GetAgentHostRetirementStatus(ctx context.Context, host *anorak_model.AgentRunner) (*AgentHostRetirementStatus, bool, error) {
	if host.Active() {
		return nil, false, nil
	}
	r, has, err := db.Get[anorak_model.AgentHostRetirement](ctx, builder.Eq{"host_id": host.ID, "retirement_id": host.RetirementID})
	if err != nil || !has {
		return nil, false, err
	}
	st := &AgentHostRetirementStatus{AgentHostRetirement: r}
	if st.PendingSaves, err = db.GetEngine(ctx).Where("host_id = ? AND state = ?", host.ID, anorak_model.SavePending).Count(new(anorak_model.AgentSave)); err != nil {
		return nil, false, err
	}
	if st.Turns, err = db.GetEngine(ctx).Where(builder.Eq{"runner_id": host.ID}.And(builder.In("state", anorak_model.LeaseActive, anorak_model.LeaseExpiring))).
		Count(new(anorak_model.AgentLease)); err != nil {
		return nil, false, err
	}
	switch {
	case r.Complete:
	case !slices.Contains(host.Capabilities.Extensions, agent.ExtensionRetirementInventory):
		st.WaitingFor = append(st.WaitingFor, WaitUpgrade)
	default:
		st.WaitingFor = append(st.WaitingFor, WaitInventory)
	}
	if r.Resolved < r.Records {
		st.WaitingFor = append(st.WaitingFor, WaitRecords)
	}
	if st.PendingSaves > 0 {
		st.WaitingFor = append(st.WaitingFor, WaitSaves)
	}
	if st.Turns > 0 {
		st.WaitingFor = append(st.WaitingFor, WaitTurns)
	}
	return st, true, nil
}

// AgentHostRetirementRecord is a record a retiring host's retirement hasn't resolved, with the state of the save of
// its work, if there is one.
type AgentHostRetirementRecord struct {
	*anorak_model.AgentHostRetirementRecord
	Save anorak_model.SaveState
}

// Current is the record as the host last reported it.
func (r *AgentHostRetirementRecord) Current() *agent.InventoryEntry {
	if r.Observed != nil {
		return r.Observed
	}
	return r.Entry
}

// ListAgentHostRetirementRecords lists a page of what a retiring host's retirement hasn't resolved, with how much there
// is; nothing for an active host.
func ListAgentHostRetirementRecords(ctx context.Context, host *anorak_model.AgentRunner, opts db.ListOptions) ([]*AgentHostRetirementRecord, int64, error) {
	if host.Active() {
		return nil, 0, nil
	}
	recs, n, err := anorak_model.FindUnresolvedAgentHostRetirementRecords(ctx, host.RetirementID, opts)
	if err != nil {
		return nil, 0, err
	}
	out := make([]*AgentHostRetirementRecord, 0, len(recs))
	for _, rec := range recs {
		r := &AgentHostRetirementRecord{AgentHostRetirementRecord: rec}
		save, has, err := anorak_model.GetAgentSaveBySubject(ctx, anorak_model.AgentSaveSubjectKey(host.ID, rec.Entry.WorkspaceReport))
		if err != nil {
			return nil, 0, err
		}
		if has {
			r.Save = save.State
		}
		out = append(out, r)
	}
	return out, n, nil
}

// GetAgentRunner returns any host, for site admins.
func GetAgentRunner(ctx context.Context, id int64) (*anorak_model.AgentRunner, error) {
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, id)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, errRunnerNotFound
	}
	return host, nil
}

// OrphanedAgentHosts lists the retiring hosts whose organization or repo is gone, and every retiring person's host, which
// only site admins see, so they can forget one whose retirement can't finish.
func OrphanedAgentHosts(ctx context.Context) ([]*anorak_model.AgentRunner, error) {
	var hosts []*anorak_model.AgentRunner
	return hosts, db.GetEngine(ctx).Where(builder.Eq{"state": anorak_model.HostRetiring}.And(builder.Or(
		builder.Eq{"level": anorak_model.HostLevelOrg}.And(builder.NotIn("owner_id", builder.Select("id").From("`user`"))),
		builder.Eq{"level": anorak_model.HostLevelRepo}.And(builder.NotIn("repo_id", builder.Select("id").From("repository"))),
		builder.Eq{"level": anorak_model.HostLevelPerson},
	))).OrderBy("id").Find(&hosts)
}
