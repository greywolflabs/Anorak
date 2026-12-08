// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"sync/atomic"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTerminalControl(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	t.Cleanup(test.MockVariableValue(&TerminalControlRenew, 20*time.Millisecond))
	ended := func(c *TerminalControl) bool {
		select {
		case <-c.Context().Done():
			return true
		default:
			return false
		}
	}

	c, err := ClaimTerminalControl(ctx, 911)
	require.NoError(t, err)
	assert.True(t, c.Live())
	_, err = ClaimTerminalControl(ctx, 911)
	require.ErrorIs(t, err, ErrTerminalControlHeld)
	// a claim taken over, as another process does once this one's expired, ends at its next renewal, and its release
	// leaves the other claim alone
	_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentTerminalControl)).Where("host_id = ?", 911).Update(map[string]any{"generation": c.Generation + 1})
	require.NoError(t, err)
	require.Eventually(t, func() bool { return ended(c) }, 5*time.Second, 10*time.Millisecond)
	assert.False(t, c.Live())
	c.Release()
	row, has, err := anorak_model.GetAgentTerminalControl(ctx, 911)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, c.Generation+1, row.Generation)
	assert.NotEmpty(t, row.Process)

	// released, the next connection claims it at once, with a new generation
	c, err = ClaimTerminalControl(ctx, 912)
	require.NoError(t, err)
	c.Release()
	assert.False(t, c.Live())
	next, err := ClaimTerminalControl(ctx, 912)
	require.NoError(t, err)
	assert.Equal(t, c.Generation+1, next.Generation)
	next.Release()

	// a renewal that starts, or ends, past the claim's deadline revives nothing, though the database, whose expiry is
	// 10 seconds further, would take it: the clock jumps 25 seconds at the first renewal's start for one host, and once
	// it answered for the other. Without its guard, each claim would renew on for good. The jump is armed before the
	// claim, and nothing else reads the clocks meanwhile.
	jump := func(calls, at *atomic.Int64) func() time.Time {
		return func() time.Time {
			if calls.Add(1) == at.Load() {
				return time.Now().Add(TerminalControlTTL - terminalControlSkew + 5*time.Second)
			}
			return time.Now()
		}
	}
	var startCalls, startAt, answerCalls, answerAt atomic.Int64
	t.Cleanup(test.MockVariableValue(&terminalControlNow, jump(&startCalls, &startAt)))
	t.Cleanup(test.MockVariableValue(&terminalControlAnswered, jump(&answerCalls, &answerAt)))
	for _, tc := range []struct {
		host        int64
		calls, at   *atomic.Int64
		nextReadsAt int64 // the jumping read, counted from the claim on
	}{
		{914, &startCalls, &startAt, 2}, // the claim reads the clock first, the renewal's start second
		{915, &answerCalls, &answerAt, 1},
	} {
		tc.at.Store(tc.calls.Load() + tc.nextReadsAt)
		c, err = ClaimTerminalControl(ctx, tc.host)
		require.NoError(t, err)
		require.Eventually(t, func() bool { return ended(c) }, 5*time.Second, 10*time.Millisecond, "host %d", tc.host)
		assert.False(t, c.Live())
		c.Release()
		tc.at.Store(0)
		row, _, err = anorak_model.GetAgentTerminalControl(ctx, tc.host)
		require.NoError(t, err)
		assert.Empty(t, row.Process, "released")
	}

	// unrenewed, a claim stops being used before it could expire by another clock
	t.Cleanup(test.MockVariableValue(&TerminalControlRenew, time.Hour))
	t.Cleanup(test.MockVariableValue(&TerminalControlTTL, terminalControlSkew+100*time.Millisecond))
	c, err = ClaimTerminalControl(ctx, 913)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return ended(c) }, 5*time.Second, 10*time.Millisecond)
	assert.False(t, c.Live())
	c.Release()
}

// TestTerminalClosures answers a host's terminal windows with those it must close: none while their person may use the
// repo's agents on it, all of theirs once the host maps them no more, the repo leaves the host, or the repo is gone.
func TestTerminalClosures(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	runner.LastOnlineUnix = timeutil.TimeStampNow() // as the heartbeat's authentication leaves it
	project := agent.TerminalWindowReport{Person: 2, Repo: f.repo.ID, Kind: agent.WorkspaceProjectFolder}
	task := agent.TerminalWindowReport{Person: 2, Repo: f.repo.ID, Kind: agent.WorkspaceBuild, Task: 3}
	gone := agent.TerminalWindowReport{Person: 2, Repo: 99999, Kind: agent.WorkspaceProjectFolder}
	beat := func(users []agent.HostUser, windows ...agent.TerminalWindowReport) []agent.TerminalWindowReport {
		cfg, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Users: users, Terminals: windows})
		require.NoError(t, err)
		return cfg.CloseTerminals
	}

	assert.Empty(t, beat(hostUsers(2), project, task), "the person may use them")
	assert.Equal(t, []agent.TerminalWindowReport{gone}, beat(hostUsers(2), project, gone), "a gone repo's")
	assert.Equal(t, []agent.TerminalWindowReport{project, task}, beat(hostUsers(4), project, task), "the host maps them no more")
	require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, 0))
	assert.Equal(t, []agent.TerminalWindowReport{project}, beat(hostUsers(2), project), "the repo left the host")

	_, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Terminals: []agent.TerminalWindowReport{{Person: 2, Repo: 1, Kind: agent.WorkspacePlan, Task: 1}}})
	assertAgentErr(t, err, "invalid")
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Terminals: make([]agent.TerminalWindowReport, agent.MaxTerminalWindows+1)})
	assertAgentErr(t, err, "invalid")
}
