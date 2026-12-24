// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentApp is an app run a host keeps for a task (docs/anorak/agents.md, "What the agent host reports"). The server's
// row is the authority: a run exists once its row does, the host's reports only move it forward, and `stopped` is
// final.
type AgentApp struct {
	ID          string              `xorm:"pk VARCHAR(36)"` // the run's UUIDv7
	OwnerID     int64               `xorm:"NOT NULL"`
	RepoID      int64               `xorm:"INDEX NOT NULL"`
	TaskID      int64               `xorm:"INDEX(task_state) NOT NULL"`
	TaskIndex   int64               `xorm:"NOT NULL"`       // as the host names the task
	DriverID    int64               `xorm:"INDEX NOT NULL"` // whose OS user runs it
	HostID      int64               `xorm:"INDEX NOT NULL"`
	Kind        agent.WorkspaceKind `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"` // the folder it runs in: the task's build folder or a project folder
	Source      agent.AppSource     `xorm:"VARCHAR(16) NOT NULL"`
	Attempt     string              `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"`       // an agent's: the attempt that started it
	Window      string              `xorm:"VARCHAR(32) INDEX NOT NULL DEFAULT ''"` // a terminal app's: its window's execution
	Opening     int64               `xorm:"NOT NULL DEFAULT 0"`                    // a project folder's terminal app's: the AgentFolderOpening it was last weighed by
	Path        string              `xorm:"VARCHAR(512) NOT NULL DEFAULT ''"`      // the page to open first
	Ran         bool                `xorm:"NOT NULL DEFAULT false"`                // it listened, so the journal says it started
	Status      string              `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`       // an ended run's exit status or signal
	State       agent.AppState      `xorm:"INDEX(task_state) VARCHAR(16) NOT NULL"`
	Ports       []int               `xorm:"JSON TEXT"`              // ascending, at most agent.MaxAppPorts; a stopped terminal app keeps its last
	Listens     bool                `xorm:"NOT NULL DEFAULT false"` // a stopped terminal app's window still listens, so its driver may open it again
	StopReason  agent.AppStopReason `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	Transitions int64               `xorm:"NOT NULL DEFAULT 0"` // the last event's number, for its ID
	StartedUnix timeutil.TimeStamp  `xorm:"NOT NULL DEFAULT 0"`
	LookedUnix  timeutil.TimeStamp  `xorm:"NOT NULL DEFAULT 0"` // written at most once a minute
	StoppedUnix timeutil.TimeStamp  `xorm:"NOT NULL DEFAULT 0"` // a live run's: since when AwaitAgentAppStop has it wait
}

func (*AgentApp) TableName() string { return "anorak_agent_app" }

// AgentAppTransition is an event a run's journal owes, written with the change of the run's row that makes it, so a
// change the journal hasn't taken yet is never lost: written to the task's journal in ID order, then deleted.
type AgentAppTransition struct {
	ID     int64      `xorm:"pk autoincr"`
	RepoID int64      `xorm:"NOT NULL"`
	TaskID int64      `xorm:"INDEX NOT NULL"`
	Run    string     `xorm:"UNIQUE(run_n) VARCHAR(36) NOT NULL"`
	N      int64      `xorm:"UNIQUE(run_n) NOT NULL"` // the run's transition number, in the event's ID
	Kind   agent.Kind `xorm:"VARCHAR(32) NOT NULL"`
	Data   string     `xorm:"TEXT NOT NULL"`
}

func (*AgentAppTransition) TableName() string { return "anorak_agent_app_transition" }

// AgentAppGrant is start_app's card, kept from its approval.requested (sealed by the server) until the driver answers
// it Always for this task, which sets DriverID: a later start of the task whose request has the same pin passes
// without a card. A takeover and the task's close remove them.
type AgentAppGrant struct {
	ID          int64              `xorm:"pk autoincr"`
	TaskID      int64              `xorm:"INDEX(task_driver_pin) NOT NULL"`
	DriverID    int64              `xorm:"INDEX(task_driver_pin) NOT NULL DEFAULT 0"` // 0 until the driver answers Always for this task
	Pin         string             `xorm:"INDEX(task_driver_pin) VARCHAR(64) NOT NULL"`
	RequestID   string             `xorm:"UNIQUE VARCHAR(36) NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*AgentAppGrant) TableName() string { return "anorak_agent_app_grant" }

func init() {
	db.RegisterModel(new(AgentApp))
	db.RegisterModel(new(AgentAppTransition))
	db.RegisterModel(new(AgentAppGrant))
}

var liveAppStates = []any{agent.AppStarting, agent.AppRunning, agent.AppStopping}

// Live reports whether the run hasn't ended.
func (a *AgentApp) Live() bool { return !a.State.Ended() }

// Serves reports whether a preview may reach a port of the run: it is running and listens there.
func (a *AgentApp) Serves(port int) bool {
	return a.State == agent.AppRunning && slices.Contains(a.Ports, port)
}

// GetAgentApp returns a run, nil when there is none.
func GetAgentApp(ctx context.Context, id string) (*AgentApp, error) {
	a, has, err := db.Get[AgentApp](ctx, builder.Eq{"id": id})
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}

// LiveAgentAppOfTask returns the task's run that hasn't ended, nil when there is none (a task has at most one).
func LiveAgentAppOfTask(ctx context.Context, taskID int64) (*AgentApp, error) {
	a, has, err := db.Get[AgentApp](ctx, builder.Eq{"task_id": taskID}.And(builder.In("state", liveAppStates...)))
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}

// appStateRank orders the states a run moves through; a report only moves a row to a later one.
func appStateRank(s agent.AppState) int {
	switch s {
	case agent.AppStarting:
		return 0
	case agent.AppRunning:
		return 1
	case agent.AppStopping:
		return 2
	default: // ended
		return 3
	}
}

// ApplyAppReport moves a run forward from its host's report, writing only while its state is still the one read, so a
// report that read it before another moved it reads again: the state only forward (an ended run stays as it ended), the ports while it hasn't
// ended, from a report that isn't behind it. It answers the row as it is now, committed, so an end it tells the host was recorded first.
func ApplyAppReport(ctx context.Context, id string, rep *agent.AppReport, now timeutil.TimeStamp) (a *AgentApp, err error) {
	for range 3 {
		if a, err = applyAppReport(ctx, id, rep, now); !errors.Is(err, errAppMoved) {
			return a, err
		}
	}
	return nil, err
}

// errAppMoved is another report moving the run between applyAppReport's read and its write.
var errAppMoved = errors.New("the app run moved")

func applyAppReport(ctx context.Context, id string, rep *agent.AppReport, now timeutil.TimeStamp) (*AgentApp, error) {
	return db.WithTx2(ctx, func(ctx context.Context) (*AgentApp, error) {
		a, has, err := db.Get[AgentApp](ctx, builder.Eq{"id": id})
		if err != nil || !has {
			return nil, err
		}
		if a.State.Ended() {
			return a, nil
		}
		was := *a
		var cols []string
		if appStateRank(rep.State) > appStateRank(a.State) {
			a.State = rep.State
			if a.Source == agent.AppSourceTerminal && a.StopReason != "" && rep.State.Ended() {
				a.State = agent.AppStopped // a stop rule ended it, whatever its window did since
			}
			cols = append(cols, "state")
			if rep.State.Ended() {
				// a reason the server gave stays: the host only carried it out
				a.StopReason, a.Status, a.StoppedUnix = cmp.Or(a.StopReason, rep.Reason), rep.Status, now
				if a.Source == agent.AppSourceTerminal && a.State == agent.AppStopped {
					a.Listens = rep.State == agent.AppStopped && rep.Reason != agent.AppStopFolderMoved // else its window's ports all went
				} else {
					a.Ports = nil
				}
				if a.State != agent.AppStopped {
					a.StopReason = ""
				}
				cols = append(cols, "stop_reason", "status", "stopped_unix", "ports", "listens")
				if err := DeleteAgentAppPreviews(ctx, a.ID); err != nil {
					return nil, err
				}
			}
		}
		if !a.State.Ended() && appStateRank(rep.State) >= appStateRank(a.State) && !slices.Equal(a.Ports, rep.Ports) { // a stale report's ports are stale too
			a.Ports = slices.Clone(rep.Ports)
			cols = append(cols, "ports")
		}
		if len(cols) == 0 {
			return a, nil
		}
		ts := appTransitions(&was, a)
		if len(ts) > 0 {
			cols = append(cols, "ran", "transitions")
		}
		a.Transitions += int64(len(ts))
		n, err := db.GetEngine(ctx).ID(a.ID).Where(builder.Eq{"state": was.State, "transitions": was.Transitions}).Cols(cols...).Update(a)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, errAppMoved // the read may predate it: read again
		}
		// after the row's update, which a concurrent report's waits on or misses, so their numbers never collide
		return a, insertTransitions(ctx, a, was.Transitions, ts)
	})
}

type appTransition struct {
	kind agent.Kind
	data any
}

// appTransitions are the events the run's change from was to a owes, in order: started once it listens, its ports
// while it runs, none included (one being stopped keeps its last), and how a run that listened ended. A run that never listened owes none: start_app told the agent why.
// It marks a as having run.
func appTransitions(was, a *AgentApp) []appTransition {
	var out []appTransition
	if !was.Ran && a.State == agent.AppRunning && len(a.Ports) > 0 {
		a.Ran = true
		out = append(out, appTransition{agent.KindPreviewStarted, agent.PreviewStarted{Run: a.ID, Ports: a.Ports, Path: cmp.Or(a.Path, "/"), Source: a.Source, Driver: a.DriverID}})
	} else if was.Ran && a.State == agent.AppRunning && !slices.Equal(was.Ports, a.Ports) {
		out = append(out, appTransition{agent.KindPreviewPorts, agent.PreviewPorts{Run: a.ID, Ports: a.Ports}})
	}
	if a.Ran && a.State.Ended() && !was.State.Ended() {
		switch a.State {
		case agent.AppStopped:
			out = append(out, appTransition{agent.KindPreviewStopped, agent.PreviewStopped{Run: a.ID, Reason: cmp.Or(a.StopReason, agent.AppStopHostStopped)}})
		case agent.AppExited:
			out = append(out, appTransition{agent.KindPreviewStopped, agent.PreviewStopped{Run: a.ID, Reason: agent.AppStopExited}})
		default:
			out = append(out, appTransition{agent.KindPreviewCrashed, agent.PreviewCrashed{Run: a.ID, Status: cmp.Or(a.Status, "lost")}})
		}
	}
	return out
}

// insertTransitions writes the events a run's change owes, numbered after last, the run's number before it.
func insertTransitions(ctx context.Context, a *AgentApp, last int64, ts []appTransition) error {
	for i, t := range ts {
		b, err := json.Marshal(t.data)
		if err != nil {
			return err
		}
		if err := db.Insert(ctx, &AgentAppTransition{RepoID: a.RepoID, TaskID: a.TaskID, Run: a.ID, N: last + int64(i) + 1, Kind: t.kind, Data: string(b)}); err != nil {
			return err
		}
	}
	return nil
}

// InsertAgentApp adds a run's row, with the event its journal owes when it listens already (a terminal app).
func InsertAgentApp(ctx context.Context, a *AgentApp) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		ts := appTransitions(&AgentApp{State: agent.AppStarting}, a)
		last := a.Transitions
		a.Transitions += int64(len(ts))
		if err := db.Insert(ctx, a); err != nil {
			return err
		}
		return insertTransitions(ctx, a, last, ts)
	})
}

// LiveAgentAppsOfDriver are a person's runs that haven't ended, on every host.
func LiveAgentAppsOfDriver(ctx context.Context, driverID int64) ([]*AgentApp, error) {
	var apps []*AgentApp
	return apps, db.GetEngine(ctx).Where(builder.Eq{"driver_id": driverID}.And(builder.In("state", liveAppStates...))).
		OrderBy("id").Find(&apps)
}

// LatestAgentAppOfTask returns the task's newest run, live or not, nil when it had none.
func LatestAgentAppOfTask(ctx context.Context, taskID int64) (*AgentApp, error) {
	var a AgentApp
	has, err := db.GetEngine(ctx).Where("task_id = ?", taskID).Desc("id").Get(&a)
	if err != nil || !has {
		return nil, err
	}
	return &a, nil
}

// StopAgentAppsOfTask has the task's live runs stop for reason, which the server decided: the host is told in the
// answer to its next heartbeat or report, and the end it reports keeps this reason.
func StopAgentAppsOfTask(ctx context.Context, taskID int64, reason agent.AppStopReason) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"task_id": taskID, "stop_reason": ""}.And(builder.In("state", liveAppStates...))).
		Cols("state", "stop_reason").Update(&AgentApp{State: agent.AppStopping, StopReason: reason})
	return err
}

// StopAgentApp has one live run of the task, of source, stop for reason, unless the server already decided its stop:
// reports whether it did.
func StopAgentApp(ctx context.Context, taskID int64, id string, source agent.AppSource, reason agent.AppStopReason) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "task_id": taskID, "source": source, "stop_reason": ""}.And(builder.In("state", liveAppStates...))).
		Cols("state", "stop_reason").Update(&AgentApp{State: agent.AppStopping, StopReason: reason})
	return n > 0, err
}

// StopAgentAppFor has a live run stop for a stop rule's reason, unless the server already decided its stop or someone
// looked at it since a was read: reports whether it did.
func StopAgentAppFor(ctx context.Context, a *AgentApp, reason agent.AppStopReason) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": a.ID, "stop_reason": "", "looked_unix": a.LookedUnix}.And(builder.In("state", liveAppStates...))).
		Cols("state", "stop_reason").Update(&AgentApp{State: agent.AppStopping, StopReason: reason})
	return n > 0, err
}

// AwaitAgentAppStop has a live run that its host's heartbeat says its agent stopped wait for the lease's report, the
// only one that may say so: stopping, for grace from the first call. It reports whether the run still waits; one the
// server gave a stop reason doesn't.
func AwaitAgentAppStop(ctx context.Context, a *AgentApp, now, grace timeutil.TimeStamp) (bool, error) {
	if !a.Live() || a.StopReason != "" {
		return false, nil
	}
	if a.StoppedUnix != 0 {
		return now < a.StoppedUnix+grace, nil
	}
	_, err := db.GetEngine(ctx).Where(builder.Eq{"id": a.ID, "stop_reason": "", "stopped_unix": 0}.And(builder.In("state", liveAppStates...))).
		Cols("state", "stopped_unix").Update(&AgentApp{State: agent.AppStopping, StoppedUnix: now})
	return true, err
}

// LiveAgentAppsOfTask are the task's runs from source that haven't ended.
func LiveAgentAppsOfTask(ctx context.Context, taskID int64, source agent.AppSource) ([]*AgentApp, error) {
	var apps []*AgentApp
	return apps, db.GetEngine(ctx).Where("task_id = ? AND source = ?", taskID, source).In("state", liveAppStates...).Find(&apps)
}

// LiveAgentAppsOfHost are a host's runs that haven't ended.
func LiveAgentAppsOfHost(ctx context.Context, hostID int64) ([]*AgentApp, error) {
	var apps []*AgentApp
	return apps, db.GetEngine(ctx).Where("host_id = ?", hostID).In("state", liveAppStates...).OrderBy("id").Find(&apps)
}

// LiveAgentAppHosts are the hosts that have runs that haven't ended.
func LiveAgentAppHosts(ctx context.Context) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table(new(AgentApp)).In("state", liveAppStates...).Distinct("host_id").Cols("host_id").Find(&ids)
}

// TerminalAppsOfFolder are the runs of the Terminal of the person's project folder in the repo on the host.
func TerminalAppsOfFolder(ctx context.Context, hostID, repoID, driverID int64) ([]*AgentApp, error) {
	return terminalApps(ctx, builder.Eq{"host_id": hostID, "repo_id": repoID, "driver_id": driverID, "kind": agent.WorkspaceProjectFolder})
}

// TerminalAppsOfTask are the runs of the task's Terminal.
func TerminalAppsOfTask(ctx context.Context, taskID int64) ([]*AgentApp, error) {
	return terminalApps(ctx, builder.Eq{"task_id": taskID})
}

func terminalApps(ctx context.Context, cond builder.Cond) ([]*AgentApp, error) {
	var apps []*AgentApp
	return apps, db.GetEngine(ctx).Where(cond.And(builder.Eq{"source": agent.AppSourceTerminal})).OrderBy("id").Find(&apps)
}

// SetAgentAppOpening notes the opening a terminal run's task was weighed by.
func SetAgentAppOpening(ctx context.Context, id string, opening int64) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("opening").Update(&AgentApp{Opening: opening})
	return err
}

// StoppedTerminalApp returns the driver's latest terminal run of the task when a stop rule ended it and its window still
// listens, nil when there is none.
func StoppedTerminalApp(ctx context.Context, taskID, driverID int64) (*AgentApp, error) {
	var a AgentApp
	has, err := db.GetEngine(ctx).Where(builder.Eq{"task_id": taskID, "driver_id": driverID, "source": agent.AppSourceTerminal}).Desc("id").Get(&a)
	if err != nil || !has || a.State != agent.AppStopped || !a.Listens {
		return nil, err
	}
	return &a, nil
}

// SetStoppedAppPorts keeps the ports the window of a stopped terminal run listens on, none once it listens no more.
func SetStoppedAppPorts(ctx context.Context, a *AgentApp, ports []int) error {
	if a.Listens == (len(ports) > 0) && (len(ports) == 0 || slices.Equal(a.Ports, ports)) {
		return nil
	}
	_, err := db.GetEngine(ctx).ID(a.ID).Where("state = ?", agent.AppStopped).Cols("ports", "listens").Update(&AgentApp{Ports: ports, Listens: len(ports) > 0})
	return err
}

// ListeningStoppedApps are a host's stopped terminal runs whose windows were last known to listen.
func ListeningStoppedApps(ctx context.Context, hostID int64) ([]*AgentApp, error) {
	var apps []*AgentApp
	return apps, db.GetEngine(ctx).Where(builder.Eq{"host_id": hostID, "listens": true}).Find(&apps)
}

// deleteAgentApps drops a task's or a repo's runs, with their previews and the events they owe.
func deleteAgentApps(ctx context.Context, cond builder.Cond) error {
	var apps []*AgentApp
	if err := db.GetEngine(ctx).Where(cond).Cols("id").Find(&apps); err != nil {
		return err
	}
	for _, a := range apps {
		if err := DeleteAgentAppPreviews(ctx, a.ID); err != nil {
			return err
		}
	}
	if _, err := db.GetEngine(ctx).Where(cond).Delete(new(AgentAppTransition)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where(cond).Delete(new(AgentApp))
	return err
}

// AgentAppTransitionsOfTask are the events the task's runs owe its journal, oldest first.
func AgentAppTransitionsOfTask(ctx context.Context, taskID int64, limit int) ([]*AgentAppTransition, error) {
	var ts []*AgentAppTransition
	return ts, db.GetEngine(ctx).Where("task_id = ?", taskID).OrderBy("id").Limit(limit).Find(&ts)
}

// TasksOwedAgentAppEvents are tasks whose runs owe their journal events, with their repos, at most limit.
func TasksOwedAgentAppEvents(ctx context.Context, limit int) (map[int64]int64, error) {
	var ts []*AgentAppTransition
	if err := db.GetEngine(ctx).Cols("repo_id", "task_id").Distinct("repo_id", "task_id").Limit(limit).Find(&ts); err != nil {
		return nil, err
	}
	tasks := make(map[int64]int64, len(ts))
	for _, t := range ts {
		tasks[t.TaskID] = t.RepoID
	}
	return tasks, nil
}

// DeleteAgentAppTransitionsOfTask drops every transition a task owes, for a task that's gone.
func DeleteAgentAppTransitionsOfTask(ctx context.Context, taskID int64) error {
	_, err := db.GetEngine(ctx).Where("task_id = ?", taskID).Delete(new(AgentAppTransition))
	return err
}

// DeleteAgentAppTransitions drops transitions the journal has taken.
func DeleteAgentAppTransitions(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := db.GetEngine(ctx).In("id", ids).Delete(new(AgentAppTransition))
	return err
}

// AddAgentAppCard keeps start_app's card, which a later answer may make a grant; once per card.
func AddAgentAppCard(ctx context.Context, taskID int64, requestID, pin string) error {
	if has, err := db.Exist[AgentAppGrant](ctx, builder.Eq{"request_id": requestID}); err != nil || has {
		return err
	}
	return db.Insert(ctx, &AgentAppGrant{TaskID: taskID, Pin: pin, RequestID: requestID})
}

// GrantAgentAppCard makes the task's card a grant of the driver who answered it Always for this task.
func GrantAgentAppCard(ctx context.Context, taskID int64, requestID string, driverID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"task_id": taskID, "request_id": requestID, "driver_id": 0}).Cols("driver_id").Update(&AgentAppGrant{DriverID: driverID})
	return err
}

// HasAgentAppGrant reports whether the driver allowed the task's start with pin for the rest of the task.
func HasAgentAppGrant(ctx context.Context, taskID, driverID int64, pin string) (bool, error) {
	if driverID <= 0 {
		return false, nil
	}
	return db.Exist[AgentAppGrant](ctx, builder.Eq{"task_id": taskID, "driver_id": driverID, "pin": pin})
}

// DeleteAgentAppGrants drops the task's grants: a takeover or its close.
func DeleteAgentAppGrants(ctx context.Context, taskID int64) error {
	_, err := db.GetEngine(ctx).Where("task_id = ?", taskID).Delete(new(AgentAppGrant))
	return err
}

// NoteAgentAppLooked writes when someone last looked at the run, at most once a minute.
func NoteAgentAppLooked(ctx context.Context, id string, now timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).ID(id).Where("looked_unix < ?", now-60).Cols("looked_unix").Update(&AgentApp{LookedUnix: now})
	return err
}
