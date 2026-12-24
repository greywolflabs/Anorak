// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentAppTransitions: a run owes its journal started once it listens, its ports while they change, and how it
// ended; one that never listened owes nothing, and a late report adds nothing.
func TestAgentAppTransitions(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	run := func(id string) {
		require.NoError(t, InsertAgentApp(ctx, &AgentApp{ID: id, OwnerID: 2, RepoID: 1, TaskID: 9, TaskIndex: 4, DriverID: 2, HostID: 1, Source: agent.AppSourceAgent, State: agent.AppStarting}))
	}
	report := func(id string, rep agent.AppReport) {
		_, err := ApplyAppReport(ctx, id, &rep, 100)
		require.NoError(t, err)
	}
	kinds := func() (out []string) {
		ts, err := AgentAppTransitionsOfTask(ctx, 9, 100)
		require.NoError(t, err)
		for _, tr := range ts {
			out = append(out, string(tr.Kind)+" "+tr.Data)
		}
		return out
	}

	const a, b = "0193b2a4-7c00-7000-8000-00000000000a", "0193b2a4-7c00-7000-8000-00000000000b"
	run(a)
	report(a, agent.AppReport{State: agent.AppRunning})
	assert.Empty(t, kinds(), "listening on nothing yet")
	report(a, agent.AppReport{State: agent.AppRunning, Ports: []int{5173}})
	report(a, agent.AppReport{State: agent.AppRunning, Ports: []int{5173}})
	report(a, agent.AppReport{State: agent.AppRunning, Ports: []int{5173, 5174}})
	report(a, agent.AppReport{State: agent.AppRunning})
	report(a, agent.AppReport{State: agent.AppRunning, Ports: []int{5173}})
	report(a, agent.AppReport{State: agent.AppStopping, Ports: []int{5174}})
	report(a, agent.AppReport{State: agent.AppStopping})
	report(a, agent.AppReport{State: agent.AppCrashed, Status: "SIGKILL", Ended: 1})
	report(a, agent.AppReport{State: agent.AppStopped, Reason: agent.AppStopAgent, Ended: 1})
	data := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	assert.Equal(t, []string{
		"x.preview.started " + data(agent.PreviewStarted{Run: a, Ports: []int{5173}, Path: "/", Source: agent.AppSourceAgent, Driver: 2}),
		"x.preview.ports " + data(agent.PreviewPorts{Run: a, Ports: []int{5173, 5174}}),
		"x.preview.ports " + data(agent.PreviewPorts{Run: a}), // and nothing as it stops: its end says that
		"x.preview.ports " + data(agent.PreviewPorts{Run: a, Ports: []int{5173}}),
		"x.preview.crashed " + data(agent.PreviewCrashed{Run: a, Status: "SIGKILL"}),
	}, kinds())
	assert.EqualValues(t, 5, unittest.AssertExistsAndLoadBean(t, &AgentApp{ID: a}).Transitions)

	run(b)
	report(b, agent.AppReport{State: agent.AppCrashed, Status: "1", Ended: 1})
	assert.Len(t, kinds(), 5, "a run that never listened owes nothing")

	owed, err := TasksOwedAgentAppEvents(ctx, 10)
	require.NoError(t, err)
	assert.Equal(t, map[int64]int64{9: 1}, owed)
	require.NoError(t, DeleteAgentAppTransitionsOfTask(ctx, 9))
	assert.Empty(t, kinds())
}

// TestAgentAppGrants: a start_app card becomes a grant only once the driver answers it, for its pin alone, and goes
// with the task's grants.
func TestAgentAppGrants(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	has := func(driver int64, pin string) bool {
		ok, err := HasAgentAppGrant(ctx, 9, driver, pin)
		require.NoError(t, err)
		return ok
	}
	require.NoError(t, AddAgentAppCard(ctx, 9, "req1", "pin1"))
	require.NoError(t, AddAgentAppCard(ctx, 9, "req1", "pin1"))
	assert.False(t, has(0, "pin1"), "an unanswered card's driver is no one")
	require.NoError(t, GrantAgentAppCard(ctx, 9, "req1", 2))
	require.NoError(t, GrantAgentAppCard(ctx, 9, "req1", 3))
	assert.True(t, has(2, "pin1"))
	assert.False(t, has(3, "pin1"), "answered once")
	assert.False(t, has(2, "pin2"))
	require.NoError(t, DeleteAgentAppGrants(ctx, 9))
	assert.False(t, has(2, "pin1"))
}

// TestAgentFolderOpening: a person has one row per repo, whose number only grows, also once its task is deleted.
func TestAgentFolderOpening(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	task := &AgentTask{OwnerID: 2, RepoID: 7, Index: 1, DriverID: 2, Title: "Shop"}
	require.NoError(t, db.Insert(ctx, task))
	opened := func(host int64) *AgentFolderOpening {
		o, err := GetAgentFolderOpening(ctx, 2, 7, host)
		require.NoError(t, err)
		return o
	}
	assert.Nil(t, opened(1))
	require.NoError(t, NoteAgentFolderOpened(ctx, 2, 7, 1, task.ID))
	require.NoError(t, NoteAgentFolderOpened(ctx, 2, 7, 3, task.ID))
	assert.Nil(t, opened(1), "another host's folder")
	assert.EqualValues(t, 2, opened(3).Opening)
	assert.Equal(t, task.ID, opened(3).TaskID)
	require.NoError(t, db.WithTx(ctx, func(ctx context.Context) error {
		_, err := DeleteAgentTaskRows(ctx, task)
		return err
	}))
	assert.Zero(t, opened(3).TaskID)
	assert.EqualValues(t, 2, opened(3).Opening)
	require.NoError(t, DeleteAgentRowsByRepo(ctx, 7))
	assert.Nil(t, opened(3))
}
