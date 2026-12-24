// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"slices"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// previewsHost is the fixture's host running apps, with every switch on, heard from now.
func previewsHost(t *testing.T, f *agentsFixture) *anorak_model.AgentRunner {
	t.Cleanup(test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(true)))
	host := fixtureRunner(t, f)
	host.Capabilities, host.LastOnlineUnix = runnerCapabilities("claude"), timeutil.TimeStampNow()
	host.Capabilities.Extensions = []string{agent.ExtensionPreviews}
	_, err := db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities", "last_online_unix").Update(host)
	require.NoError(t, err)
	return host
}

func TestPreviewAppReports(t *testing.T) {
	f := newAgentsFixture(t)
	caps := runnerCapabilities("claude")
	caps.Extensions = []string{agent.ExtensionPreviews}
	host := previewsHost(t, f)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentTask{ID: 7, OwnerID: 2, RepoID: 1, Index: 3, DriverID: 2, Title: "Shop", Phase: agent.PhaseBuild, Status: agent.StatusIdle, WorkspaceMode: agent.WorkspaceWorktree}))
	other := &anorak_model.AgentRunner{Level: anorak_model.HostLevelInstance, UUID: newAgentID(), TokenHash: newAgentID(), Capabilities: caps}
	require.NoError(t, db.Insert(f.ctx, other))
	run := func(id string, hostID int64, state agent.AppState) *anorak_model.AgentApp {
		a := &anorak_model.AgentApp{ID: id, OwnerID: 2, RepoID: 1, TaskID: 7, TaskIndex: 3, DriverID: 2, HostID: hostID, Source: agent.AppSourceAgent, State: state, StartedUnix: timeutil.TimeStampNow()}
		require.NoError(t, db.Insert(f.ctx, a))
		return a
	}
	report := func(id string, state agent.AppState, ports ...int) agent.AppReport {
		r := agent.AppReport{Run: id, Person: 2, Repo: 1, Kind: agent.WorkspaceBuild, Task: 3, Source: agent.AppSourceAgent, State: state, Ports: ports}
		if state.Ended() {
			r.Ended = 1
		}
		if state == agent.AppStopped {
			r.Reason = agent.AppStopAgent
		}
		return r
	}
	beat := func(h *anorak_model.AgentRunner, apps ...agent.AppReport) *agent.RunnerConfig {
		cfg, err := RunnerHeartbeat(f.ctx, h, &agent.HeartbeatRequest{Capabilities: &h.Capabilities, Users: hostUsers(2), Apps: apps})
		require.NoError(t, err)
		return cfg
	}
	row := func(id string) *anorak_model.AgentApp {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: id})
	}

	a, b, c := newAgentID(), newAgentID(), newAgentID()
	run(a, host.ID, agent.AppStarting)
	run(b, other.ID, agent.AppRunning)
	run(c, host.ID, agent.AppStopped)

	cfg := beat(host, report(a, agent.AppRunning, 5173))
	assert.Empty(t, cfg.StopApps)
	assert.Equal(t, agent.AppRunning, row(a).State)
	assert.Equal(t, []int{5173}, row(a).Ports)
	assert.Contains(t, cfg.ReservedPorts, setting.AnorakAgents.PreviewPortFirst)
	assert.Contains(t, cfg.ReservedPorts, setting.AnorakAgents.PreviewPortLast)
	assert.LessOrEqual(t, len(cfg.ReservedPorts), agent.MaxReservedPorts)

	// only forward: a late report of starting changes nothing
	beat(host, report(a, agent.AppStarting))
	assert.Equal(t, agent.AppRunning, row(a).State)
	assert.Equal(t, []int{5173}, row(a).Ports)

	// a run the server doesn't have, another host's, another task's, and a stopped one are told to stop
	ghost := report(newAgentID(), agent.AppRunning, 3000)
	elsewhere := report(b, agent.AppRunning, 3000)
	otherTask := report(a, agent.AppRunning, 5173)
	otherTask.Task = 4
	cfg = beat(host, ghost, elsewhere, report(c, agent.AppRunning, 8080))
	assert.ElementsMatch(t, []string{ghost.Run, b, c}, stopRuns(t, cfg.StopApps))
	assert.Equal(t, agent.AppStopped, row(c).State, "stopped is final")
	assert.Equal(t, agent.AppRunning, row(b).State, "another host's report changes nothing")
	cfg = beat(host, otherTask)
	assert.Equal(t, []string{a}, stopRuns(t, cfg.StopApps))

	// an end is recorded, then confirmed, and confirmed again when the answer was lost
	for range 2 {
		cfg = beat(host, report(a, agent.AppCrashed))
		assert.Equal(t, []string{a}, stopRuns(t, cfg.StopApps))
		assert.Equal(t, agent.AppCrashed, row(a).State)
		assert.Empty(t, row(a).Ports)
	}

	// a host without ext:previews is told nothing about apps
	plain := &anorak_model.AgentRunner{Level: anorak_model.HostLevelInstance, UUID: newAgentID(), TokenHash: newAgentID(), Capabilities: runnerCapabilities("claude")}
	require.NoError(t, db.Insert(f.ctx, plain))
	cfg = beat(plain)
	assert.Empty(t, cfg.StopApps)
	assert.Empty(t, cfg.ReservedPorts)
}

func stopRuns(t *testing.T, stops []agent.AppStop) []string {
	runs := make([]string, 0, len(stops))
	for _, s := range stops {
		assert.True(t, s.Reason.Valid())
		runs = append(runs, s.Run)
	}
	return runs
}

func TestPreviewsAllowed(t *testing.T) {
	f := newAgentsFixture(t)
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	caps := runnerCapabilities("claude")
	caps.Extensions = []string{agent.ExtensionPreviews}
	host := &anorak_model.AgentRunner{Capabilities: caps}
	allowed := func() bool {
		ok, err := PreviewsAllowed(f.ctx, repo, host)
		require.NoError(t, err)
		return ok
	}
	assert.True(t, allowed(), "on by default")
	require.NoError(t, anorak_model.SetAgentPreviews(f.ctx, false))
	assert.False(t, allowed(), "the instance's off switch")
	require.NoError(t, anorak_model.SetAgentPreviews(f.ctx, true))
	assert.True(t, allowed())
	require.NoError(t, anorak_model.SetAgentRepoPreviews(f.ctx, repo.ID, false))
	assert.False(t, allowed(), "the repo's off switch")
	require.NoError(t, anorak_model.SetAgentRepoPreviews(f.ctx, repo.ID, true))
	assert.True(t, allowed())
	defer test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(false))()
	assert.False(t, allowed(), "app.ini decides over the saved switch")
	anorak_model.PreviewsINI = optional.None[bool]()
	host.Capabilities.Extensions = nil
	assert.False(t, allowed(), "a host that doesn't run apps")
}

// TestAppStopRules: each stop rule ends a task's app through its host with one event that names the rule, and nothing
// starts it again; looking at it, a working agent and a server that just started keep an app nobody used for hours.
func TestAppStopRules(t *testing.T) {
	f := newAgentsFixture(t)
	host := previewsHost(t, f)
	update := func(id any, cols string, bean any) {
		_, err := db.GetEngine(f.ctx).ID(id).Cols(cols).Update(bean)
		require.NoError(t, err)
	}
	beat := func(rep agent.AppReport, users ...int64) []agent.AppStop {
		cfg, err := RunnerHeartbeat(f.ctx, host, &agent.HeartbeatRequest{Capabilities: &host.Capabilities, Users: hostUsers(users...), Apps: []agent.AppReport{rep}})
		require.NoError(t, err)
		return cfg.StopApps
	}
	load := func(id string) *anorak_model.AgentApp {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: id})
	}
	// started is a task whose turn ended, with its app running, both ago
	started := func(t *testing.T, ago time.Duration) (*anorak_model.AgentTask, agent.AppReport) {
		index := f.create()
		attempt, gen := f.lease(index)
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindTurnCompleted, f.task(index).TurnID, agent.TurnCompleted{})})
		require.NoError(t, err)
		task, then := f.task(index), time.Now().Add(-ago).Unix()
		_, err = db.GetEngine(f.ctx).Where("task_id = ?", task.ID).Cols("ended_unix").Update(&anorak_model.AgentTurn{EndedUnix: then})
		require.NoError(t, err)
		run := newAgentID()
		require.NoError(t, anorak_model.InsertAgentApp(f.ctx, &anorak_model.AgentApp{
			ID: run, OwnerID: 2, RepoID: 1, TaskID: task.ID, TaskIndex: index, DriverID: 2, HostID: host.ID, Kind: agent.WorkspaceBuild,
			Source: agent.AppSourceAgent, State: agent.AppRunning, Ports: []int{5173}, StartedUnix: timeutil.TimeStamp(then),
		}))
		return task, agent.AppReport{Run: run, Person: 2, Repo: 1, Kind: agent.WorkspaceBuild, Task: index, Source: agent.AppSourceAgent, State: agent.AppRunning, Ports: []int{5173}}
	}
	ended := func(t *testing.T, task *anorak_model.AgentTask, rep agent.AppReport, want agent.AppStopReason) {
		rep.State, rep.Ports, rep.Reason, rep.Ended = agent.AppStopped, nil, want, 1
		for range 2 { // confirmed again when the answer was lost
			assert.Equal(t, []agent.AppStop{{Run: rep.Run, Reason: want}}, beat(rep, 2))
		}
		row := load(rep.Run)
		assert.Equal(t, agent.AppStopped, row.State)
		assert.Equal(t, want, row.StopReason)
		assert.Len(t, slices.DeleteFunc(journalKinds(t, f, task.Index), func(k agent.Kind) bool { return k != agent.KindPreviewStopped }), 1)
		app := f.task(task.Index).App
		assert.Equal(t, agent.AppStopped, app.State)
		assert.Equal(t, want, app.Reason)
		assert.NotZero(t, app.Ended)
	}

	for name, c := range map[string]struct {
		rule func(t *testing.T, task *anorak_model.AgentTask) (undo func())
		want agent.AppStopReason
		ago  time.Duration
	}{
		"Completed": {func(_ *testing.T, task *anorak_model.AgentTask) func() {
			f.must(task.Index, AgentCommand{Op: OpClose})
			return func() { f.must(task.Index, AgentCommand{Op: OpReopen}) }
		}, agent.AppStopCompleted, 0},
		"Archived": {func(_ *testing.T, task *anorak_model.AgentTask) func() {
			f.must(task.Index, AgentCommand{Op: OpArchive})
			return func() { f.must(task.Index, AgentCommand{Op: OpReopen}) }
		}, agent.AppStopArchived, 0},
		"Takeover": {func(_ *testing.T, task *anorak_model.AgentTask) func() {
			update(task.ID, "driver_id", &anorak_model.AgentTask{DriverID: 4})
			return func() { update(task.ID, "driver_id", &anorak_model.AgentTask{DriverID: 2}) }
		}, agent.AppStopTakeover, 0},
		"InstanceOff": {func(*testing.T, *anorak_model.AgentTask) func() {
			return test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(false))
		}, agent.AppStopSwitchedOff, 0},
		"RepoOff": {func(t *testing.T, _ *anorak_model.AgentTask) func() {
			require.NoError(t, anorak_model.SetAgentRepoPreviews(f.ctx, 1, false))
			return func() { require.NoError(t, anorak_model.SetAgentRepoPreviews(f.ctx, 1, true)) }
		}, agent.AppStopSwitchedOff, 0},
		"AgentsOff": {func(*testing.T, *anorak_model.AgentTask) func() {
			return test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))
		}, agent.AppStopSwitchedOff, 0},
		"AnotherHost": {func(t *testing.T, _ *anorak_model.AgentTask) func() {
			other := &anorak_model.AgentRunner{Level: anorak_model.HostLevelInstance, UUID: newAgentID(), TokenHash: newAgentID()}
			require.NoError(t, db.Insert(f.ctx, other))
			require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, 1, other.ID))
			return func() { require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, 1, host.ID)) }
		}, agent.AppStopAccessRevoked, 0},
		"Idle": {func(*testing.T, *anorak_model.AgentTask) func() { return func() {} }, agent.AppStopIdle, 3 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			task, rep := started(t, c.ago)
			if c.want != agent.AppStopIdle {
				assert.Empty(t, beat(rep, 2))
				assert.Equal(t, agent.AppRunning, load(rep.Run).State)
			}
			undo := c.rule(t, task)
			stops := beat(rep, 2)
			undo()
			assert.Equal(t, []agent.AppStop{{Run: rep.Run, Reason: c.want}}, stops)
			assert.Equal(t, agent.AppStopping, load(rep.Run).State, "until its host says it ended")
			ended(t, task, rep, c.want)
		})
	}

	t.Run("NotMapped", func(t *testing.T) {
		task, rep := started(t, 0)
		assert.Equal(t, []agent.AppStop{{Run: rep.Run, Reason: agent.AppStopAccessRevoked}}, beat(rep, 4))
		ended(t, task, rep, agent.AppStopAccessRevoked)
	})

	// issue 1427: the heartbeat comes before the turn's own report
	t.Run("AgentStopped", func(t *testing.T) {
		stopped := func() (*anorak_model.AgentTask, agent.AppReport) {
			task, rep := started(t, 0)
			rep.State, rep.Ports, rep.Reason, rep.Ended = agent.AppStopped, nil, agent.AppStopAgent, 1
			return task, rep
		}
		task, rep := stopped()
		f.must(task.Index, AgentCommand{Op: OpMessage, Mode: agent.PhasePlan, Text: "stop it", AfterSeq: f.task(task.Index).HeadSeq})
		attempt, gen := f.lease(task.Index)
		assert.Empty(t, beat(rep, 2))
		assert.Equal(t, agent.AppStopping, load(rep.Run).State)
		_, err := AgentLeaseReportApp(f.ctx, host, attempt, gen, rep.Run, rep)
		require.NoError(t, err)
		ended(t, task, rep, agent.AppStopAgent)

		task, rep = stopped() // no turn says so, and a heartbeat can't
		assert.Empty(t, beat(rep, 2))
		update(rep.Run, "stopped_unix", &anorak_model.AgentApp{StoppedUnix: timeutil.TimeStampNow() - appAgentStopWait})
		assert.Equal(t, []agent.AppStop{{Run: rep.Run, Reason: agent.AppStopHostStopped}}, beat(rep, 2))
		assert.Equal(t, agent.AppStopHostStopped, f.task(task.Index).App.Reason)
	})

	t.Run("KeptRunning", func(t *testing.T) {
		task, rep := started(t, 3*time.Hour)
		restore := test.MockVariableValue(&setting.AppStartTime, time.Now())
		assert.Empty(t, beat(rep, 2), "the server's own outage")
		restore()
		update(rep.Run, "looked_unix", &anorak_model.AgentApp{LookedUnix: timeutil.TimeStampNow() - 7000})
		assert.Empty(t, beat(rep, 2), "its driver looked at it")
		update(rep.Run, "looked_unix", &anorak_model.AgentApp{})
		update(task.ID, "status", &anorak_model.AgentTask{Status: agent.StatusRunning})
		assert.Empty(t, beat(rep, 2), "the agent works")
		update(task.ID, "status", &anorak_model.AgentTask{Status: agent.StatusIdle})
		_, err := db.GetEngine(f.ctx).Where("task_id = ?", task.ID).Cols("ended_unix").Update(&anorak_model.AgentTurn{EndedUnix: time.Now().Unix() - 7000})
		require.NoError(t, err)
		assert.Empty(t, beat(rep, 2), "its turn ended since")

		stale := load(rep.Run)
		update(rep.Run, "looked_unix", &anorak_model.AgentApp{LookedUnix: timeutil.TimeStampNow()})
		marked, err := anorak_model.StopAgentAppFor(f.ctx, stale, agent.AppStopIdle)
		require.NoError(t, err)
		assert.False(t, marked, "looked at since the rule read it")
	})

	t.Run("Deleted", func(t *testing.T) {
		task, rep := started(t, 0)
		require.NoError(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, task.Index, false))
		unittest.AssertNotExistsBean(t, &anorak_model.AgentApp{ID: rep.Run})
		unittest.AssertNotExistsBean(t, &anorak_model.AgentAppTransition{Run: rep.Run})
		want := []agent.AppStop{{Run: rep.Run, Reason: agent.AppStopAccessRevoked}}
		assert.Equal(t, want, beat(rep, 2))
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
		assert.True(t, HostRunsApps(host))
		assert.Equal(t, want, beat(rep, 2), "also while agents are off")
	})
	t.Run("AgentsOffTerminal", func(t *testing.T) {
		task := f.task(f.create())
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
		assert.Empty(t, beat(agent.AppReport{Person: 2, Repo: 1, Kind: agent.WorkspaceBuild, Task: task.Index, Source: agent.AppSourceTerminal, State: agent.AppRunning, Ports: []int{5173}, Window: "0123456789abcdef0123456789abcdef"}, 2))
		unittest.AssertNotExistsBean(t, &anorak_model.AgentApp{TaskID: task.ID})
	})

	t.Run("HostGone", func(t *testing.T) {
		task, rep := started(t, 3*time.Hour)
		heard := func(ago timeutil.TimeStamp) {
			update(host.ID, "last_online_unix", &anorak_model.AgentRunner{LastOnlineUnix: timeutil.TimeStampNow() - ago})
		}
		heard(3600)
		require.NoError(t, endAppsWithoutHost(f.ctx))
		assert.Equal(t, agent.AppRunning, load(rep.Run).State, "it may still run there")
		heard(3 * 3600)
		require.NoError(t, endAppsWithoutHost(f.ctx))
		assert.Equal(t, agent.AppStopped, load(rep.Run).State)
		assert.Equal(t, agent.AppStopHostGone, f.task(task.Index).App.Reason)
		assert.Equal(t, []agent.AppStop{{Run: rep.Run, Reason: agent.AppStopHostGone}}, beat(rep, 2), "told once it is back")

		_, rep = started(t, 0)
		update(rep.Run, "host_id", &anorak_model.AgentApp{HostID: 999})
		require.NoError(t, endAppsWithoutHost(f.ctx))
		assert.Equal(t, agent.AppStopHostGone, load(rep.Run).StopReason, "forgotten")
		heard(0)
	})

	t.Run("HostOff", func(t *testing.T) {
		_, rep := started(t, 0)
		host.Capabilities.Extensions = nil
		cfg, err := RunnerHeartbeat(f.ctx, host, &agent.HeartbeatRequest{Capabilities: &host.Capabilities, Users: hostUsers(2)})
		require.NoError(t, err)
		assert.Empty(t, cfg.StopApps)
		assert.Equal(t, agent.AppStopSwitchedOff, load(rep.Run).StopReason)
	})
}
