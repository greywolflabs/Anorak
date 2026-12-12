// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentBlockedTurn keeps a known blocker on a workspace_blocked turn.failed and drops any other, and offers the
// host's page for the task's failure only to whoever may open it, read again each time.
func TestAgentBlockedTurn(t *testing.T) {
	f := newAgentsFixture(t)
	fail := func(d agent.TurnFailed) (agent.TurnFailed, *anorak_model.AgentTask) {
		index := f.create()
		attempt, gen := f.lease(index)
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindTurnFailed, f.task(index).TurnID, d)})
		require.NoError(t, err)
		events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 500)
		require.NoError(t, err)
		var got agent.TurnFailed
		for _, e := range events {
			if e.Kind == agent.KindTurnFailed {
				require.NoError(t, json.Unmarshal(e.Data, &got))
			}
		}
		return got, f.task(index)
	}
	got, _ := fail(agent.TurnFailed{Reason: "engine_error", Blocker: agent.BlockerUnattributed})
	assert.Empty(t, got.Blocker, "only a blocked turn names a blocker")
	got, _ = fail(agent.TurnFailed{Reason: agent.FailWorkspaceBlocked, Blocker: "made_up"})
	assert.Empty(t, got.Blocker, "an unknown code is dropped, the turn kept")
	got, task := fail(agent.TurnFailed{Reason: agent.FailWorkspaceBlocked, Blocker: agent.BlockerUnattributed})
	assert.Equal(t, agent.TurnFailed{Reason: agent.FailWorkspaceBlocked, Blocker: agent.BlockerUnattributed}, got)
	assert.Equal(t, agent.FailWorkspaceBlocked, task.FailReason)

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	page := func(doer *user_model.User) *BlockedHost {
		b, has, err := TaskBlockedHost(f.ctx, doer, task)
		require.NoError(t, err)
		assert.Equal(t, has, b != nil)
		return b
	}
	assert.Equal(t, &BlockedHost{Turn: task.TurnID, Link: "/-/admin/agents/hosts/1"}, page(admin), "a site admin opens any host's page")
	assert.Nil(t, page(f.user), "the instance's host is the site admins'")
	assert.Nil(t, page(nil))

	setHost := func(level anorak_model.HostLevel, ownerID, repoID int64) {
		_, err := db.GetEngine(f.ctx).ID(1).Cols("level", "owner_id", "repo_id").Update(&anorak_model.AgentRunner{Level: level, OwnerID: ownerID, RepoID: repoID})
		require.NoError(t, err)
	}
	setHost(anorak_model.HostLevelRepo, 0, f.repo.ID)
	assert.Equal(t, &BlockedHost{Turn: task.TurnID, Link: f.repo.Link() + "/settings/agents/hosts/1"}, page(f.user), "the repo's admin opens its own host's page")
	assert.Nil(t, page(other), "someone who doesn't manage the host gets the words only")
	setHost(anorak_model.HostLevelPerson, f.user.ID, 0)
	assert.Equal(t, &BlockedHost{Turn: task.TurnID, Own: true}, page(f.user), "a person's own host is theirs to check")
	_, err := db.DeleteByID[anorak_model.AgentRunner](f.ctx, 1)
	require.NoError(t, err)
	assert.Nil(t, page(admin), "a host gone since")
}

// TestAgentHostBlockers names a blocker's person, repo and detail only as far as the host page's viewer may see them.
func TestAgentHostBlockers(t *testing.T) {
	f := newAgentsFixture(t)
	entry := func(person, repo int64) agent.InventoryEntry {
		return agent.InventoryEntry{
			WorkspaceReport: agent.WorkspaceReport{Person: person, OSUser: "anorak-u2", OSUID: 1002, Repo: repo, Kind: agent.WorkspaceMirror, Gen: 1},
			State:           "ready", Blocker: &agent.Blocker{Code: agent.BlockerAccountCollision, Detail: "/srv/anorak-sandboxes/anorak-u2"},
		}
	}
	host := f.host()
	host.Blockers = &agent.BlockerReport{Entries: []agent.InventoryEntry{entry(2, f.repo.ID), entry(9, 999)}, Total: 2}
	blockers, err := AgentHostBlockers(f.ctx, host, true)
	require.NoError(t, err)
	require.Len(t, blockers, 2)
	assert.Equal(t, []string{"user2", f.repo.FullName(), "/srv/anorak-sandboxes/anorak-u2"}, []string{blockers[0].PersonName, blockers[0].RepoName, blockers[0].Detail})
	assert.Equal(t, []string{"user9", ""}, []string{blockers[1].PersonName, blockers[1].RepoName}, "a site admin sees everyone; a repo that's gone")
	assert.Equal(t, agent.BlockerAccountCollision, blockers[0].Code())
	assert.Equal(t, entry(2, f.repo.ID).Identity().Key()[:12], blockers[0].ID(), "the ID agent-runner clear takes")

	host.Level, host.OwnerID = anorak_model.HostLevelOrg, 3 // an org the repo isn't in
	blockers, err = AgentHostBlockers(f.ctx, host, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"user2", "", ""}, []string{blockers[0].PersonName, blockers[0].RepoName, blockers[0].Detail}, "a repo outside the host's scope and the host's own words stay hidden")
	assert.Empty(t, blockers[1].PersonName, "someone the host doesn't map")
}
