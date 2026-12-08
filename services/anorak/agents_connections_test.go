// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentConnections lists the hosts whose report maps the doer, with their sign-ins there: never a retiring host, a
// host mapping only others, the built-in host for anyone but the owner, which comes first, or a repo's host that no repo
// whose agents they may run uses, since any repo admin can register a host claiming to map anyone.
func TestAgentConnections(t *testing.T) {
	f := newAgentsFixture(t)
	laptop := fixtureRunner(t, f) // maps user 2, who has Claude connected on it
	laptop.Name = "laptop"
	laptop.Capabilities.Engines = append(laptop.Capabilities.Engines, agent.EngineInfo{Name: "codex", Version: "0.167.2", Logins: []agent.Login{agent.LoginSubscription}})
	laptop.Capabilities.Extensions = []string{agent.ExtensionEngineLogin}
	_, err := db.GetEngine(f.ctx).ID(laptop.ID).Cols("name", "capabilities").Update(laptop)
	require.NoError(t, err)
	host := func(name string, state anorak_model.HostState, builtin bool, users ...int64) *anorak_model.AgentRunner {
		h := &anorak_model.AgentRunner{
			Level: anorak_model.HostLevelInstance, UUID: newAgentID(), TokenHash: newAgentID(), Name: name, State: state, Builtin: builtin,
			Capabilities: agent.Capabilities{Engines: []agent.EngineInfo{{Name: "claude", Logins: []agent.Login{agent.LoginSubscription}}}},
		}
		if name == "repo-box" {
			h.Level, h.RepoID = anorak_model.HostLevelRepo, f.repo.ID
		}
		require.NoError(t, db.Insert(f.ctx, h))
		require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, h, hostUsers(users...), agent.ReportFormat2))
		return h
	}
	host("built-in", anorak_model.HostActive, true, 2)
	host("going", anorak_model.HostRetiring, false, 2)
	host("theirs", anorak_model.HostActive, false, 4)
	repoBox := host("repo-box", anorak_model.HostActive, false, 2, 4)

	names := func(userID int64) (names []string) {
		list, err := AgentConnections(f.ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: userID}))
		require.NoError(t, err)
		for _, h := range list {
			names = append(names, h.Name)
		}
		return names
	}
	assert.Equal(t, []string{"laptop"}, names(2), "the built-in host maps the owner only, and there is none")
	assert.Equal(t, []string{"theirs"}, names(4))
	assert.Empty(t, names(5))

	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, 2, anorak_model.AgentPolicyWriters))
	assert.Equal(t, []string{"built-in", "laptop"}, names(2))
	require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, repoBox.ID))
	assert.Equal(t, []string{"built-in", "laptop", "repo-box"}, names(2), "their repo runs its agents on it")
	assert.Equal(t, []string{"theirs"}, names(4), "a repo whose agents they can't run")
	require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, laptop.ID))
	before, err := AgentConnections(f.ctx, f.user)
	require.NoError(t, err)
	assert.Nil(t, before[1].Engines[1].Connection, "never signed in")
	_, err = anorak_model.SetAgentConnection(f.ctx, 2, laptop.ID, "codex", false, agent.LoginSubscription, "")
	require.NoError(t, err)

	list, err := AgentConnections(f.ctx, f.user)
	require.NoError(t, err)
	got := list[1]
	assert.True(t, got.Online)
	assert.True(t, got.SignIn)
	assert.False(t, list[0].SignIn, "a host that doesn't say it opens sign-in terminals")
	require.Len(t, got.Engines, 2)
	assert.Equal(t, "claude", got.Engines[0].Name)
	require.NotNil(t, got.Engines[0].Connection)
	assert.True(t, got.Engines[0].Connection.Connected)
	assert.Equal(t, agent.LoginSubscription, got.Engines[0].Connection.Login)
	require.NotNil(t, got.Engines[1].Connection, "signed out")
	assert.False(t, got.Engines[1].Connection.Connected)
	assert.NotZero(t, got.Engines[1].Connection.Checked)
	assert.Equal(t, []string{"claude"}, RunnableEngines(list))

	_, err = anorak_model.SetAgentConnection(f.ctx, 2, laptop.ID, "codex", true, agent.LoginAPIKey, "")
	require.NoError(t, err)
	list, err = AgentConnections(f.ctx, f.user)
	require.NoError(t, err)
	assert.True(t, list[1].Engines[1].Connection.Connected)
	assert.False(t, list[1].Engines[1].Connection.Runnable, "the host runs codex on subscriptions only")
	assert.Equal(t, []string{"claude"}, RunnableEngines(list))
}
