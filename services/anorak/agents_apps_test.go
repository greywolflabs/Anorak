// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestApplyPreviewEvent: the task's app is the latest run started for its current driver, as the server's own events
// tell it; another driver's run, a runner's event and another run's end change nothing, and a takeover clears it.
func TestApplyPreviewEvent(t *testing.T) {
	const run, other = "0193b2a4-7c00-7000-8000-000000000001", "0193b2a4-7c00-7000-8000-000000000002"
	task := &anorak_model.AgentTask{DriverID: 2, Status: agent.StatusIdle}
	apply := func(kind agent.Kind, d any, mod ...func(*agent.Envelope)) {
		b, _ := json.Marshal(d)
		e := &agent.Envelope{Kind: kind, Time: time.Unix(1700000000, 0), Actor: agent.Actor{Type: agent.ActorSystem}, Data: b}
		for _, m := range mod {
			m(e)
		}
		assert.NoError(t, applyEventState(task, e))
	}
	byRunner := func(e *agent.Envelope) { e.Actor, e.Turn = agent.Actor{Type: agent.ActorRunner}, "t1" }

	apply(agent.KindPreviewStarted, agent.PreviewStarted{Run: run, Ports: []int{5173}, Path: "/", Source: agent.AppSourceAgent, Driver: 3})
	assert.Nil(t, task.App, "another driver's run")
	apply(agent.KindPreviewStarted, agent.PreviewStarted{Run: run, Ports: []int{5173}, Path: "/", Source: agent.AppSourceAgent, Driver: 2}, byRunner)
	assert.Nil(t, task.App, "only the server writes them")
	apply(agent.KindPreviewStarted, agent.PreviewStarted{Run: run, Ports: []int{5173}, Path: "//evil", Source: agent.AppSourceAgent, Driver: 2})
	assert.Nil(t, task.App, "bad data changes nothing")

	apply(agent.KindPreviewStarted, agent.PreviewStarted{Run: run, Ports: []int{5173}, Path: "/", Source: agent.AppSourceAgent, Driver: 2})
	assert.Equal(t, &agent.TaskApp{Run: run, State: agent.AppRunning, Ports: []int{5173}, Path: "/", Source: agent.AppSourceAgent}, task.App)
	apply(agent.KindPreviewPorts, agent.PreviewPorts{Run: run, Ports: []int{5173, 5174}})
	assert.Equal(t, []int{5173, 5174}, task.App.Ports)
	apply(agent.KindPreviewPorts, agent.PreviewPorts{Run: run})
	assert.Empty(t, task.App.Ports, "listening on none for the moment")
	assert.Equal(t, agent.AppRunning, task.App.State)
	apply(agent.KindPreviewPorts, agent.PreviewPorts{Run: run, Ports: []int{5173, 5174}})
	apply(agent.KindPreviewCrashed, agent.PreviewCrashed{Run: other, Status: "1"})
	assert.Equal(t, agent.AppRunning, task.App.State, "another run's end")
	apply(agent.KindPreviewStopped, agent.PreviewStopped{Run: run, Reason: agent.AppStopExited})
	assert.Equal(t, &agent.TaskApp{Run: run, State: agent.AppExited, Ports: []int{5173, 5174}, Path: "/", Source: agent.AppSourceAgent, Ended: 1700000000}, task.App)

	apply(agent.KindPreviewStarted, agent.PreviewStarted{Run: other, Ports: []int{3000}, Path: "/", Source: agent.AppSourceAgent, Driver: 2})
	apply(agent.KindPreviewStopped, agent.PreviewStopped{Run: other, Reason: agent.AppStopAgent})
	assert.Equal(t, &agent.TaskApp{Run: other, State: agent.AppStopped, Ports: []int{3000}, Path: "/", Source: agent.AppSourceAgent, Reason: agent.AppStopAgent, Ended: 1700000000}, task.App)
	apply(agent.KindPreviewCrashed, agent.PreviewCrashed{Run: other, Status: "SIGKILL"})
	assert.Equal(t, agent.AppCrashed, task.App.State, "the last word, as the journal says")

	byUser := func(e *agent.Envelope) { e.Actor = agent.Actor{Type: agent.ActorUser, UserID: 3} }
	apply(agent.KindTaskTakeover, agent.TaskTakeover{FromUserID: 2, ToUserID: 3, Checkpoint: agent.CheckpointNotNeeded}, byUser)
	assert.Nil(t, task.App)
}

// TestAppTakeoverAndLostRuns: a takeover stops the task's app and drops its grants, but a rebuild of the projection
// changes no run; the host is told to stop the run with the takeover's reason. A heartbeat listing every app ends the
// runs it left out: one that never reached the host's record as never started, one that listened as stopped.
func TestAppTakeoverAndLostRuns(t *testing.T) {
	f := newAgentsFixture(t)
	host := previewsHost(t, f)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentTask{ID: 7, OwnerID: 2, RepoID: 1, Index: 3, DriverID: 2, Title: "Shop", Phase: agent.PhaseBuild, Status: agent.StatusIdle, WorkspaceMode: agent.WorkspaceWorktree}))
	now := timeutil.TimeStampNow()
	row := func(id string, state agent.AppState, ran bool, started timeutil.TimeStamp) {
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentApp{
			ID: id, OwnerID: 2, RepoID: 1, TaskID: 7, TaskIndex: 3, DriverID: 2, HostID: host.ID, Kind: agent.WorkspaceBuild,
			Source: agent.AppSourceAgent, State: state, Ran: ran, Ports: []int{5173}, StartedUnix: started, Attempt: newAgentID(),
		}))
	}
	load := func(id string) *anorak_model.AgentApp {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: id})
	}
	running := newAgentID()
	row(running, agent.AppRunning, true, now)
	require.NoError(t, anorak_model.AddAgentAppCard(f.ctx, 7, "req1", "pin1"))
	require.NoError(t, anorak_model.GrantAgentAppCard(f.ctx, 7, "req1", 2))

	task := &anorak_model.AgentTask{ID: 7, RepoID: 1, DriverID: 3}
	takeover := &agent.Envelope{Kind: agent.KindTaskTakeover, Actor: agent.Actor{Type: agent.ActorUser, UserID: 3}, Data: json.Value(`{"from_user_id":2,"to_user_id":3}`)}
	require.NoError(t, projectAppRows(f.ctx, task, takeover, false))
	assert.Equal(t, agent.AppRunning, load(running).State, "a rebuild leaves runs as they are")
	require.NoError(t, projectAppRows(f.ctx, task, takeover, true))
	assert.Equal(t, agent.AppStopping, load(running).State)
	assert.Equal(t, agent.AppStopTakeover, load(running).StopReason)
	granted, err := anorak_model.HasAgentAppGrant(f.ctx, 7, 2, "pin1")
	require.NoError(t, err)
	assert.False(t, granted)

	report := agent.AppReport{Run: running, Person: 2, Repo: 1, Kind: agent.WorkspaceBuild, Task: 3, Source: agent.AppSourceAgent, State: agent.AppRunning, Ports: []int{5173}}
	cfg, err := RunnerHeartbeat(f.ctx, host, &agent.HeartbeatRequest{Capabilities: &host.Capabilities, Users: hostUsers(2), Apps: []agent.AppReport{report}})
	require.NoError(t, err)
	assert.Equal(t, []agent.AppStop{{Run: running, Reason: agent.AppStopTakeover}}, cfg.StopApps)

	lost, gone, fresh := newAgentID(), newAgentID(), newAgentID()
	row(lost, agent.AppStarting, false, now-appStartGrace-1)
	row(gone, agent.AppRunning, true, now-appStartGrace-1)
	row(fresh, agent.AppStarting, false, now)
	_, err = RunnerHeartbeat(f.ctx, host, &agent.HeartbeatRequest{Capabilities: &host.Capabilities, Users: hostUsers(2), Apps: []agent.AppReport{report}, AppsAll: true})
	require.NoError(t, err)
	assert.Equal(t, agent.AppCrashed, load(lost).State)
	assert.Equal(t, "not started", load(lost).Status)
	assert.Equal(t, agent.AppStopped, load(gone).State)
	assert.Equal(t, agent.AppStopHostStopped, load(gone).StopReason)
	assert.Equal(t, agent.AppStarting, load(fresh).State, "its start may still be on its way")
	assert.Equal(t, agent.AppStopping, load(running).State, "listed, so it ends when the host says so")
}

// TestTerminalApp: a build window's first ports make its task's terminal run, later ones move them, and a heartbeat
// listing every app without the window ends it, and its ports coming back make a new one, unless a stop rule closed
// the last; a window of a task someone else drives makes nothing.
func TestTerminalApp(t *testing.T) {
	f := newAgentsFixture(t)
	host := previewsHost(t, f)
	task := &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: 5, DriverID: 2, Title: "Shop", Phase: agent.PhaseBuild, Status: agent.StatusIdle, WorkspaceMode: agent.WorkspaceWorktree}
	require.NoError(t, db.Insert(f.ctx, task))
	const window = "0123456789abcdef0123456789abcdef"
	report := func(person int64, ports ...int) agent.AppReport {
		return agent.AppReport{Person: person, Repo: 1, Kind: agent.WorkspaceBuild, Task: 5, Source: agent.AppSourceTerminal, State: agent.AppRunning, Ports: ports, Window: window}
	}
	beat := func(all bool, apps ...agent.AppReport) *agent.RunnerConfig {
		cfg, err := RunnerHeartbeat(f.ctx, host, &agent.HeartbeatRequest{Capabilities: &host.Capabilities, Users: hostUsers(2, 3), Apps: apps, AppsAll: all})
		require.NoError(t, err)
		return cfg
	}
	rows := func() (out []*anorak_model.AgentApp) {
		require.NoError(t, db.GetEngine(f.ctx).Where("task_id = ?", task.ID).Find(&out))
		return out
	}

	beat(false, report(3, 3000))
	assert.Empty(t, rows(), "not the driver's window")
	beat(false, report(2, 3000))
	require.Len(t, rows(), 1)
	run := rows()[0]
	assert.Equal(t, agent.AppSourceTerminal, run.Source)
	assert.Equal(t, agent.AppRunning, run.State)
	assert.True(t, run.Ran)
	beat(false, report(2, 3000, 3001))
	assert.Equal(t, []int{3000, 3001}, rows()[0].Ports)
	beat(true)
	require.Len(t, rows(), 1)
	assert.Equal(t, agent.AppExited, rows()[0].State)
	beat(false, report(2, 3000))
	require.Len(t, rows(), 2, "its ports came back: a dev server restarted in the terminal")
	beat(true)
	beat(false, report(2, 3000))
	all := rows()
	require.Len(t, all, 3)
	latest := slices.MaxFunc(all, func(a, b *anorak_model.AgentApp) int { return strings.Compare(a.ID, b.ID) })
	assert.Equal(t, agent.AppRunning, latest.State)
	reopen := func() error { return ReopenTerminalApp(f.ctx, task.ID, 2) }
	require.ErrorIs(t, reopen(), ErrNoStoppedApp, "its app runs")

	// the driver changed and changed back: the takeover closed the preview, the process stayed, and only they open it again
	drivenBy := func(id int64) {
		_, err := db.GetEngine(f.ctx).ID(task.ID).Cols("driver_id").Update(&anorak_model.AgentTask{DriverID: id})
		require.NoError(t, err)
	}
	load := func() *anorak_model.AgentApp {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: latest.ID})
	}
	require.NoError(t, anorak_model.StopAgentAppsOfTask(f.ctx, task.ID, agent.AppStopTakeover))
	drivenBy(3)
	cfg := beat(false, report(2, 3000, 3001))
	assert.Empty(t, cfg.StopApps, "the process is the person's own")
	assert.Equal(t, agent.AppStopped, load().State)
	assert.Equal(t, agent.AppStopTakeover, load().StopReason)
	beat(false, report(2, 3000, 3002))
	assert.Equal(t, []int{3000, 3002}, load().Ports, "kept fresh, to open it again")
	require.ErrorIs(t, ReopenTerminalApp(f.ctx, task.ID, 3), ErrNoStoppedApp, "someone else's terminal")
	require.ErrorIs(t, reopen(), ErrNoStoppedApp, "they don't drive the task")
	drivenBy(2)
	beat(false, report(2, 3000, 3002))
	assert.Len(t, rows(), 3, "a run a stop rule closed stays closed while the window lives")
	require.NoError(t, reopen())
	again, err := anorak_model.LiveAgentAppOfTask(f.ctx, task.ID)
	require.NoError(t, err)
	assert.Equal(t, []int{3000, 3002}, again.Ports)
	assert.Equal(t, window, again.Window)
	require.ErrorIs(t, reopen(), ErrNoStoppedApp, "once")
	beat(false, report(2, 3000))
	assert.Len(t, rows(), 4, "its window reports the new run")

	_, err = anorak_model.StopAgentAppFor(f.ctx, again, agent.AppStopIdle)
	require.NoError(t, err)
	beat(true)
	again = unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: again.ID})
	assert.Equal(t, agent.AppStopped, again.State, "the rule closed it, whatever its window did since")
	require.ErrorIs(t, reopen(), ErrNoStoppedApp, "its window listens no more")
}

// TestFolderTerminalApp: an app of a shared project folder's Terminal is the task's the driver last opened the Terminal
// from, else the one's whose turn last used the folder, and never two tasks' at once.
func TestFolderTerminalApp(t *testing.T) {
	f := newAgentsFixture(t)
	host := previewsHost(t, f)
	conn := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: host.ID})
	newTask := func(index, driver int64) *anorak_model.AgentTask {
		task := &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: index, DriverID: driver, Title: "Shop", Phase: agent.PhaseBuild, Status: agent.StatusIdle, WorkspaceMode: agent.WorkspaceProject}
		require.NoError(t, db.Insert(f.ctx, task))
		return task
	}
	a, b, theirs := newTask(5, 2), newTask(6, 2), newTask(7, 4)
	turns := 0
	turn := func(task *anorak_model.AgentTask, age int64, worked bool) {
		turns++
		id := fmt.Sprintf("turn-%d", turns)
		now := timeutil.TimeStampNow()
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentTurn{OwnerID: 2, RepoID: 1, TaskID: task.ID, TurnID: id, Mode: agent.PhaseBuild, EndedUnix: int64(now)}))
		attempt := &anorak_model.AgentAttempt{OwnerID: 2, RepoID: 1, TaskID: task.ID, TurnID: id, AttemptID: id, RunnerID: host.ID, ConnectionID: conn.ID, Gen: 1}
		require.NoError(t, db.Insert(f.ctx, attempt))
		_, err := db.GetEngine(f.ctx).ID(attempt.ID).NoAutoTime().Cols("created_unix").Update(&anorak_model.AgentAttempt{CreatedUnix: now.Add(-age)})
		require.NoError(t, err)
		kind := agent.KindTurnFailed
		if worked {
			kind = agent.KindToolCall
		}
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentEvent{OwnerID: 2, RepoID: 1, TaskID: task.ID, Seq: int64(1000 + turns), TaskEvent: id, Kind: string(kind), TurnID: id}))
	}
	window := "0123456789abcdef0123456789abcdef"
	beat := func(all bool, ports ...int) {
		req := &agent.HeartbeatRequest{Capabilities: &host.Capabilities, Users: hostUsers(2, 3), AppsAll: all}
		if len(ports) > 0 {
			req.Apps = []agent.AppReport{{Person: 2, Repo: 1, Kind: agent.WorkspaceProjectFolder, Source: agent.AppSourceTerminal, State: agent.AppRunning, Ports: ports, Window: window}}
		}
		cfg, err := RunnerHeartbeat(f.ctx, host, req)
		require.NoError(t, err)
		assert.Empty(t, cfg.StopApps, "the process is the person's own")
	}
	open := func(task *anorak_model.AgentTask) {
		require.NoError(t, NoteFolderTerminalOpened(f.ctx, host, 2, 1, task))
	}
	latest := func(task *anorak_model.AgentTask) *anorak_model.AgentApp {
		runs, err := anorak_model.TerminalAppsOfTask(f.ctx, task.ID)
		require.NoError(t, err)
		require.NotEmpty(t, runs)
		return runs[len(runs)-1]
	}
	liveIn := func(want *anorak_model.AgentTask, msg string) { // its only live terminal run
		t.Helper()
		runs, err := anorak_model.TerminalAppsOfFolder(f.ctx, host.ID, 1, 2)
		require.NoError(t, err)
		var live []int64
		for _, r := range runs {
			if r.Live() {
				live = append(live, r.TaskIndex)
			}
		}
		if want == nil {
			assert.Empty(t, live, msg)
			return
		}
		assert.Equal(t, []int64{want.Index}, live, msg)
	}

	open(theirs)
	beat(false, 3000)
	liveIn(nil, "opened from no task of theirs, and no turn used the folder")
	turn(a, 3600, true)
	for range folderTurnsRead {
		turn(b, 3500, false)
	}
	beat(false, 3000)
	liveIn(a, "the task whose turn last used the folder, not one the folder refused")
	assert.Equal(t, agent.WorkspaceProjectFolder, latest(a).Kind)

	open(b)
	liveIn(b, "at once, to the task the Terminal was opened from")
	moved := latest(a)
	assert.Equal(t, agent.AppStopped, moved.State)
	assert.Equal(t, agent.AppStopTerminalMoved, moved.StopReason)
	assert.False(t, moved.Listens)
	assert.Equal(t, []int{3000}, latest(b).Ports)
	require.ErrorIs(t, ReopenTerminalApp(f.ctx, a.ID, 2), ErrNoStoppedApp, "it shows in the other task")
	beat(false, 3000, 3001)
	liveIn(b, "its window reports the new run")
	assert.Equal(t, []int{3000, 3001}, latest(b).Ports)

	open(nil)
	liveIn(a, "opened without a task: the one whose turn last used the folder")
	turn(b, 3400, true)
	beat(false, 3000)
	liveIn(a, "a turn moves no app, an opening does")
	open(theirs)
	liveIn(b, "someone else's task is no task of theirs")

	// a stop rule closes the preview, which stays closed until the driver opens the Terminal from another task
	setStatus := func(task *anorak_model.AgentTask, status agent.Status) {
		_, err := db.GetEngine(f.ctx).ID(task.ID).Cols("status").Update(&anorak_model.AgentTask{Status: status})
		require.NoError(t, err)
	}
	require.NoError(t, anorak_model.StopAgentAppsOfTask(f.ctx, b.ID, agent.AppStopCompleted))
	setStatus(b, agent.StatusDone)
	beat(false, 3000)
	beat(false, 3000)
	liveIn(nil, "completing a task shows its app in no other")
	assert.Equal(t, agent.AppStopCompleted, latest(b).StopReason)
	open(b)
	liveIn(nil, "a closed task shows no app")
	open(a)
	liveIn(a, "opened from another task")
	assert.Equal(t, agent.AppStopCompleted, latest(b).StopReason, "it keeps why it stopped")
	setStatus(b, agent.StatusIdle)
	require.ErrorIs(t, ReopenTerminalApp(f.ctx, b.ID, 2), ErrNoStoppedApp, "the other task's now")

	// an app the task's agent runs is never stopped for it
	agents := &anorak_model.AgentApp{ID: newAgentID(), OwnerID: 2, RepoID: 1, TaskID: b.ID, TaskIndex: 6, DriverID: 2, HostID: host.ID, Kind: agent.WorkspaceProjectFolder, Source: agent.AppSourceAgent, State: agent.AppStarting, StartedUnix: timeutil.TimeStampNow()}
	require.NoError(t, anorak_model.InsertAgentApp(f.ctx, agents))
	open(b)
	liveIn(a, "the task has an app running")
	assert.Equal(t, agent.AppStarting, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentApp{ID: agents.ID}).State)
	_, err := anorak_model.ApplyAppReport(f.ctx, agents.ID, &agent.AppReport{State: agent.AppExited}, timeutil.TimeStampNow())
	require.NoError(t, err)
	beat(false, 3000)
	liveIn(b, "once that one ended")

	// Open preview is later than any opening, and only for a window that listens
	reopened := latest(b)
	_, err = anorak_model.StopAgentAppFor(f.ctx, reopened, agent.AppStopIdle)
	require.NoError(t, err)
	beat(false, 3000)
	require.NoError(t, ReopenTerminalApp(f.ctx, b.ID, 2))
	beat(false, 3000)
	liveIn(b, "opened again")
	_, err = anorak_model.StopAgentAppFor(f.ctx, latest(b), agent.AppStopIdle)
	require.NoError(t, err)
	beat(true)
	require.ErrorIs(t, ReopenTerminalApp(f.ctx, b.ID, 2), ErrNoStoppedApp, "its window listens no more")

	// its window going says why: closed for another task's turn, or by itself
	window = strings.Repeat("1", 32)
	beat(false, 3000)
	liveIn(b, "a new window's")
	beat(true)
	assert.Equal(t, agent.AppExited, latest(b).State)
	window = strings.Repeat("2", 32)
	beat(false, 3000)
	turn(a, 0, true)
	beat(true)
	assert.Equal(t, agent.AppStopped, latest(b).State)
	assert.Equal(t, agent.AppStopFolderMoved, latest(b).StopReason)
	assert.False(t, latest(b).Listens)

	require.NoError(t, db.WithTx(f.ctx, func(ctx context.Context) error {
		_, err := anorak_model.DeleteAgentTaskRows(ctx, b)
		return err
	}))
	window = strings.Repeat("3", 32)
	beat(false, 3000)
	liveIn(a, "the task it was opened from is gone: the one whose turn last used the folder")
}
