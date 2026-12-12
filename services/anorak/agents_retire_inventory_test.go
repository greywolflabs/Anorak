// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRetirementInventory registers a retiring host's records page by page, resolves each only on its removal with
// what the server knows (a save's receipt, a deleted repo, or absence with no save under way), and deletes the host
// once the inventory is complete and resolved, keeping its saves.
func TestRetirementInventory(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, runner.ID, 1, 2))
	ws := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceProjectFolder, Gen: 1}
	mirror := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceMirror, Gen: 2}
	pending := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: 1, Gen: 3}
	entry := func(r agent.WorkspaceReport) agent.InventoryEntry {
		return agent.InventoryEntry{WorkspaceReport: r, State: "ready"}
	}
	id, err := RetireAgentHost(f.ctx, runner)
	require.NoError(t, err)
	page := func(n int, complete bool, records ...agent.InventoryEntry) (*agent.RetirementProgress, error) {
		return ReceiveRetirementPage(f.ctx, runner, &agent.RetirementPage{Retirement: id, Page: n, Records: records, Complete: complete})
	}
	conflict := func(_ *agent.RetirementProgress, err error) {
		t.Helper()
		assertAgentErr(t, err, "retirement_conflict")
	}

	conflict(page(1, false, entry(ws)))
	p, err := page(0, false, entry(ws), entry(mirror))
	require.NoError(t, err)
	assert.Equal(t, agent.RetirementProgress{Retirement: id, NextPage: 1, Records: 2}, *p)
	_, err = page(0, false, entry(ws), entry(mirror))
	require.NoError(t, err, "the same page again")
	conflict(page(0, false, entry(ws)))
	changed := entry(ws)
	changed.State = "removing"
	conflict(page(0, false, changed, entry(mirror))) // the same records with another state are another page
	conflict(page(1, false, entry(mirror)))
	conflict(ReceiveRetirementPage(f.ctx, runner, &agent.RetirementPage{Retirement: "01a1eb52-d2a5-71c2-82d5-86848515dcf0", Page: 1, Records: []agent.InventoryEntry{entry(pending)}}))
	empty := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspacePlan, Task: 1, Gen: 4}
	unattributed := agent.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{OSUser: "anorak-u2", OSUID: -1, Repo: 99999, Kind: agent.WorkspaceMirror, Gen: 5}, State: "ready", Blocker: &agent.Blocker{Code: agent.BlockerUnattributed}}
	quarantined := agent.InventoryEntry{WorkspaceReport: pending, Quarantine: "1-build-1-3", Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}}
	_, err = page(1, false, entry(pending), entry(empty), unattributed, quarantined)
	require.NoError(t, err)

	// removals: each only with what the server knows, the whole batch or nothing
	removed := func(rms ...agent.RetirementRemoval) (*agent.RetirementProgress, error) {
		return AcknowledgeRetirementRemovals(f.ctx, runner, &agent.RetirementRemovals{Retirement: id, Removals: rms})
	}
	gone := func(r agent.WorkspaceReport, basis agent.RemovalBasis, d *agent.SaveReceipt) agent.RetirementRemoval {
		return agent.RetirementRemoval{Subject: entry(r).Identity(), Basis: basis, Disposition: d, ProgramsGone: true, RelaysGone: true}
	}
	save, err := EnsureAgentSave(f.ctx, runner, ws, agent.SaveRetired, nil)
	require.NoError(t, err)
	receipt := &agent.SaveReceipt{Operation: save.Operation, SavedID: save.ID, Checksum: "c0ffee"}
	_, err = removed(gone(ws, agent.BasisSaved, receipt))
	assertAgentErr(t, err, "retirement_unresolved") // a pending save is no receipt
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentSave)).ID(save.ID).Update(map[string]any{"state": anorak_model.SaveComplete, "checksum": "c0ffee"})
	require.NoError(t, err)
	_, err = removed(gone(ws, agent.BasisSaved, &agent.SaveReceipt{Operation: save.Operation, SavedID: save.ID, Checksum: "bad"}))
	assertAgentErr(t, err, "retirement_unresolved") // nor another receipt
	_, err = EnsureAgentSave(f.ctx, runner, pending, agent.SaveRetired, nil)
	require.NoError(t, err)
	_, err = removed(gone(ws, agent.BasisSaved, receipt), gone(pending, agent.BasisConfirmedAbsent, nil))
	assertAgentErr(t, err, "retirement_unresolved") // work being saved is never given up because its folder went
	p, err = removed(gone(ws, agent.BasisSaved, receipt), gone(mirror, agent.BasisConfirmedAbsent, nil))
	require.NoError(t, err)
	assert.Equal(t, 2, p.Resolved, "the batch that failed resolved nothing")
	assert.Len(t, p.Accepted, 2)
	_, err = removed(gone(mirror, agent.BasisConfirmedAbsent, nil))
	require.NoError(t, err, "the same word again")
	_, err = removed(gone(mirror, agent.BasisRepoDeleted, nil))
	assertAgentErr(t, err, "retirement_conflict") // a different word for a resolved record
	_, err = removed(gone(pending, agent.BasisRepoDeleted, nil))
	assertAgentErr(t, err, "retirement_unresolved") // the repo isn't deleted
	_, err = AcknowledgeRetirementRemovals(f.ctx, runner, &agent.RetirementRemovals{Retirement: id, Removals: []agent.RetirementRemoval{{Subject: quarantined.Identity(), Basis: agent.BasisConfirmedAbsent, ProgramsGone: true, RelaysGone: true}}})
	assertAgentErr(t, err, "retirement_unresolved") // a quarantine of work being saved, gone by hand
	emptySave, err := EnsureAgentSave(f.ctx, runner, empty, agent.SaveRetired, nil)
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentSave)).ID(emptySave.ID).Update(map[string]any{"state": anorak_model.SaveEmpty})
	require.NoError(t, err)
	_, err = removed(gone(empty, agent.BasisSaved, receipt))
	assertAgentErr(t, err, "retirement_unresolved") // an empty save's receipt is its empty one
	_, err = AcknowledgeRetirementRemovals(f.ctx, runner, &agent.RetirementRemovals{Retirement: id, Removals: []agent.RetirementRemoval{
		gone(empty, agent.BasisSaved, &agent.SaveReceipt{Operation: emptySave.Operation, Empty: true}),
		{Subject: unattributed.Identity(), Basis: agent.BasisRepoDeleted, ProgramsGone: true, RelaysGone: true}, // nobody's mirror of a repo that is gone
	}})
	require.NoError(t, err)
	_, err = EnsureAgentSave(f.ctx, runner, mirror, agent.SaveRetired, nil)
	require.ErrorIs(t, err, errSaveNoEvidence, "a late heartbeat starts no save of a record accounted for as gone")
	onlyQuarantined := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: 1, Gen: 6}
	lost := agent.InventoryEntry{WorkspaceReport: onlyQuarantined, Quarantine: "1-build-1-6", Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}}
	clearedQ := agent.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: 1, Gen: 7}, Quarantine: "1-build-1-7", Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}}
	_, err = page(2, false, lost, clearedQ)
	require.NoError(t, err)
	_, err = AcknowledgeRetirementRemovals(f.ctx, runner, &agent.RetirementRemovals{Retirement: id, Removals: []agent.RetirementRemoval{{Subject: lost.Identity(), Basis: agent.BasisConfirmedAbsent, ProgramsGone: true, RelaysGone: true}}})
	require.NoError(t, err)
	_, err = EnsureAgentSave(f.ctx, runner, onlyQuarantined, agent.SaveRetired, nil)
	require.ErrorIs(t, err, errSaveNoEvidence, "nor of a workspace whose quarantine was accounted for")
	// a quarantined folder a clear saved goes on that save's receipt, the quarantine being part of the save's key
	clearedQ.Clear = &agent.ClearRequest{Attempt: 1}
	qsave, err := ensureAgentSave(f.ctx, runner, clearedQ, agent.SaveCleared, nil, nil)
	require.NoError(t, err)
	_, err = AcknowledgeRetirementRemovals(f.ctx, runner, &agent.RetirementRemovals{Retirement: id, Removals: []agent.RetirementRemoval{{Subject: clearedQ.Identity(), Basis: agent.BasisConfirmedAbsent, ProgramsGone: true, RelaysGone: true}}})
	assertAgentErr(t, err, "retirement_unresolved") // nor gone unsaved while its save is pending
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentSave)).ID(qsave.ID).Update(map[string]any{"state": anorak_model.SaveComplete, "checksum": "c0ffee"})
	require.NoError(t, err)
	_, err = AcknowledgeRetirementRemovals(f.ctx, runner, &agent.RetirementRemovals{Retirement: id, Removals: []agent.RetirementRemoval{
		{Subject: clearedQ.Identity(), Basis: agent.BasisSaved, Disposition: &agent.SaveReceipt{Operation: qsave.Operation, SavedID: qsave.ID, Checksum: "c0ffee"}, ProgramsGone: true, RelaysGone: true},
	}})
	require.NoError(t, err)
	unregistered := ws
	unregistered.Gen = 8
	_, err = removed(gone(unregistered, agent.BasisConfirmedAbsent, nil))
	assertAgentErr(t, err, "retirement_conflict") // a record the inventory never named

	// complete, but a record is left: the host stays
	p, err = page(3, true)
	require.NoError(t, err)
	assert.True(t, p.Complete)
	assert.False(t, p.Finalized)
	late := ws
	late.Gen = 9
	conflict(page(4, false, entry(late))) // nothing after the last page
	_, err = page(3, true)
	require.NoError(t, err, "the last page again")

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID)) // the repo's deletion cancels the pending save
	p, err = AcknowledgeRetirementRemovals(f.ctx, runner, &agent.RetirementRemovals{Retirement: id, Removals: []agent.RetirementRemoval{
		gone(pending, agent.BasisRepoDeleted, nil),
		{Subject: quarantined.Identity(), Basis: agent.BasisRepoDeleted, ProgramsGone: true, RelaysGone: true},
	}})
	require.NoError(t, err)
	assert.True(t, p.Finalized, "complete and resolved: the host goes")
	unittest.AssertNotExistsBean(t, &anorak_model.AgentRunner{ID: runner.ID})
	unittest.AssertNotExistsBean(t, &anorak_model.AgentHostRetirement{HostID: runner.ID})
	unittest.AssertNotExistsBean(t, &anorak_model.AgentHostRetirementRecord{RetirementID: id})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: save.ID}) // its saves stay
	require.ErrorIs(t, anorak_model.SetAgentHostUsers(f.ctx, runner, hostUsers(2), agent.ReportFormat2), anorak_model.ErrAgentHostGone, "a heartbeat begun before can't map people on it again")
	unittest.AssertNotExistsBean(t, &anorak_model.AgentHostUser{HostID: runner.ID})
}

// TestRetirementWaitsForLeases keeps a host whose inventory is complete and resolved while a lease of it is left.
func TestRetirementWaitsForLeases(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	_, _, _, err := GrantLease(f.ctx, f.repo, index, runner.ID, 1)
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTask)).Where("id = ?", f.task(index).ID).Update(map[string]any{"pending_stop": ""})
	require.NoError(t, err)
	require.NoError(t, db.WithTx(f.ctx, func(ctx context.Context) error {
		_, err := anorak_model.MarkAgentHostRetiring(ctx, runner.ID, "01a1eb52-d2a5-71c2-82d5-86848515dcf1")
		return err
	}))
	p, err := ReceiveRetirementPage(f.ctx, runner, &agent.RetirementPage{Retirement: "01a1eb52-d2a5-71c2-82d5-86848515dcf1", Page: 0, Complete: true})
	require.NoError(t, err)
	assert.False(t, p.Finalized, "its lease is left")
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: runner.ID})
}
