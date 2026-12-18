// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"sync"
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
)

func TestAgentTables(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	first, err := NextAgentTaskIndex(ctx, 7)
	require.NoError(t, err)
	var mu sync.Mutex
	seen := map[int64]bool{first: true}
	var g errgroup.Group
	for range 8 {
		g.Go(func() error {
			idx, err := NextAgentTaskIndex(ctx, 7)
			mu.Lock()
			defer mu.Unlock()
			assert.False(t, seen[idx], "index %d handed out twice", idx)
			seen[idx] = true
			return err
		})
	}
	require.NoError(t, g.Wait())
	assert.Len(t, seen, 9)

	task := &AgentTask{OwnerID: 2, RepoID: 7, Index: first, Phase: agent.PhasePlan, Status: agent.StatusQueued, CreatorID: 2, DriverID: 2}
	require.NoError(t, db.Insert(ctx, task))
	assert.Error(t, db.Insert(ctx, &AgentTask{OwnerID: 2, RepoID: 7, Index: first, Phase: agent.PhasePlan, Status: agent.StatusQueued}), "an index is unique in its repo")
	require.NoError(t, db.Insert(ctx, &AgentTask{OwnerID: 2, RepoID: 8, Index: first, Phase: agent.PhasePlan, Status: agent.StatusQueued}), "but not across repos")

	got, has, err := GetAgentTask(ctx, 7, first)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, task.ID, got.ID)

	lease := func() *AgentLease {
		return &AgentLease{OwnerID: 2, RepoID: 7, TaskID: task.ID, AttemptID: "a", Gen: 1, RunnerID: 1, State: LeaseActive, ExpiresAt: 1}
	}
	require.NoError(t, db.Insert(ctx, lease()))
	assert.Error(t, db.Insert(ctx, lease()), "a task has one lease row, so never two active leases")

	conn := func() *AgentConnection {
		return &AgentConnection{OwnerID: 2, RunnerID: 1, Engine: "claude", Login: agent.LoginSubscription, Status: ConnectionConnected}
	}
	require.NoError(t, db.Insert(ctx, conn()))
	assert.Error(t, db.Insert(ctx, conn()), "one connection per person, runner and engine")

	turn := &AgentTurn{OwnerID: 2, RepoID: 7, TaskID: task.ID, TurnID: "t", Mode: agent.PhasePlan, Identity: agent.TurnIdentity{DriverID: 2, Engine: "claude"}, Seq: 2}
	require.NoError(t, db.Insert(ctx, turn))
	loaded := unittest.AssertExistsAndLoadBean(t, &AgentTurn{TurnID: "t"})
	assert.Equal(t, "claude", loaded.Identity.Engine)

	require.NoError(t, db.Insert(ctx, &AgentRepoDefault{OwnerID: 2, RepoID: 7}, &AgentRepoDefault{OwnerID: 4, RepoID: 7}))
	require.NoError(t, MoveAgentRowsToOwner(ctx, 7, 3))
	unittest.AssertExistsAndLoadBean(t, &AgentTask{ID: task.ID, OwnerID: 3})
	unittest.AssertExistsAndLoadBean(t, &AgentLease{TaskID: task.ID, OwnerID: 3})
	unittest.AssertExistsAndLoadBean(t, &AgentRepoDefault{RepoID: 7, OwnerID: 2}) // each person keeps their defaults
	unittest.AssertExistsAndLoadBean(t, &AgentRepoDefault{RepoID: 7, OwnerID: 4})

	require.NoError(t, DeleteAgentRowsByRepo(ctx, 7))
	unittest.AssertNotExistsBean(t, &AgentTask{RepoID: 7})
	unittest.AssertNotExistsBean(t, &AgentLease{RepoID: 7})
	unittest.AssertNotExistsBean(t, &AgentTurn{RepoID: 7})
	unittest.AssertNotExistsBean(t, &AgentRepoDefault{RepoID: 7})
	unittest.AssertExistsAndLoadBean(t, &AgentTask{RepoID: 8})
	unittest.AssertExistsAndLoadBean(t, &AgentConnection{OwnerID: 2}) // a connection belongs to its person, not a repo
}

func TestSetAgentConnection(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	report := func(r agent.ConnectionReport) bool {
		r.Engine = "codex"
		changed, err := SetAgentConnection(ctx, 2, 1, r)
		require.NoError(t, err)
		return changed
	}
	set := func(connected bool, login agent.Login, account string) bool {
		return report(agent.ConnectionReport{Connected: connected, Login: login, Account: account})
	}
	row := func() *AgentConnection {
		return unittest.AssertExistsAndLoadBean(t, &AgentConnection{OwnerID: 2, RunnerID: 1, Engine: "codex"})
	}
	assert.True(t, set(true, agent.LoginSubscription, "plus"), "a first report")
	assert.False(t, set(true, agent.LoginSubscription, "plus"), "the same again is only a newer check")
	assert.True(t, set(true, agent.LoginSubscription, "pro"))
	assert.True(t, set(true, agent.LoginAPIKey, "pro"))

	assert.True(t, report(agent.ConnectionReport{Result: agent.CheckFailed, Note: "busy"}))
	c := row()
	assert.Equal(t, ConnectionConnected, c.Status, "a failed check keeps the sign-in")
	assert.Equal(t, agent.LoginAPIKey, c.Login)
	assert.Equal(t, "pro", c.Account)
	assert.True(t, c.CheckFailed)
	assert.Equal(t, "busy", c.Note)
	assert.True(t, set(true, agent.LoginAPIKey, "pro"), "a check that works clears it")
	assert.False(t, row().CheckFailed)
	assert.Empty(t, row().Note)

	assert.True(t, report(agent.ConnectionReport{Result: agent.SignInUnusable, Note: "not eligible"}))
	assert.Equal(t, ConnectionUnusable, row().Status)
	assert.Equal(t, "not eligible", row().Note)

	assert.True(t, set(false, agent.LoginSubscription, ""))
	c = row()
	assert.Equal(t, agent.LoginAPIKey, c.Login, "signing out keeps the login it had")
	assert.Empty(t, c.Note)
	assert.False(t, set(false, agent.LoginSubscription, ""))
}
