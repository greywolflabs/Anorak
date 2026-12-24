// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"maps"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/timeutil"

	"github.com/google/uuid"
)

// An app a driver starts by hand in a Terminal (docs/anorak/agents.md, "An app started in the Terminal" and "Shared
// project folders"): its window's ports are its run, a build folder's window's its task's, and a project folder's
// window's the task's its person last opened the Terminal from.

// folderTurnsRead is how many of a project folder's latest turns say whether it moved.
const folderTurnsRead = 20

// terminalApp takes a host's report of the ports a terminal window listens on (decision K): its first report with
// ports makes the window's run, later ones move its ports, and a reopened window ends the run before. A run a stop rule
// ended stays ended until its driver opens the preview again (ReopenTerminalApp) or, in a project folder, opens the
// Terminal from another task; one whose ports all went (a dev server restarted) is followed by a new run. The tasks
// whose runs changed go into touched, by repo.
func terminalApp(ctx context.Context, host *anorak_model.AgentRunner, rep *agent.AppReport, now timeutil.TimeStamp, touched map[int64]int64) error {
	release, err := globallock.Lock(ctx, appsPersonLockKey(rep.Person)) // an opening of the Terminal may move the run meanwhile
	if err != nil {
		return err
	}
	defer release()
	return terminalAppLocked(ctx, host, rep, now, touched)
}

// terminalAppLocked is terminalApp under the lock of the person's apps.
func terminalAppLocked(ctx context.Context, host *anorak_model.AgentRunner, rep *agent.AppReport, now timeutil.TimeStamp, touched map[int64]int64) error {
	var owner *anorak_model.AgentTask // whose a new run is
	runs := func(ctx context.Context) ([]*anorak_model.AgentApp, error) {
		return anorak_model.TerminalAppsOfFolder(ctx, host.ID, rep.Repo, rep.Person)
	}
	if rep.Kind == agent.WorkspaceBuild {
		task, has, err := anorak_model.GetAgentTask(ctx, rep.Repo, rep.Task)
		if err != nil || !has || task.NodeRunID != 0 {
			return err
		}
		owner = task
		runs = func(ctx context.Context) ([]*anorak_model.AgentApp, error) {
			return anorak_model.TerminalAppsOfTask(ctx, task.ID)
		}
	}
	all, err := runs(ctx)
	if err != nil {
		return err
	}
	run := windowRun(all, rep.Window)
	var opening int64
	if rep.Kind == agent.WorkspaceProjectFolder {
		opened, err := anorak_model.GetAgentFolderOpening(ctx, rep.Person, rep.Repo, host.ID)
		if err != nil {
			return err
		}
		if opened != nil {
			opening = opened.Opening
		}
		// a run keeps its task until the next opening, a turn using the folder ends its window
		if run == nil || opening > run.Opening || !run.Live() && !run.Listens {
			if owner, err = folderAppTask(ctx, host.ID, rep.Person, rep.Repo, opened); err != nil {
				return err
			}
		}
	}
	switch {
	case owner != nil && (run == nil || run.State.Ended() && run.State != agent.AppStopped || run.TaskID != owner.ID):
		if made, err := startTerminalRun(ctx, host, owner, rep, opening, runs, run, now, touched); err != nil || made {
			return err
		}
	case run != nil && opening > run.Opening:
		if err := anorak_model.SetAgentAppOpening(ctx, run.ID, opening); err != nil {
			return err
		}
	}
	if run == nil {
		return nil
	}
	touched[run.TaskID] = run.RepoID
	switch {
	case run.Live():
		if run.StopReason == "" && (owner == nil || owner.DriverID == rep.Person) {
			if run, err = anorak_model.ApplyAppReport(ctx, run.ID, &agent.AppReport{State: agent.AppRunning, Ports: rep.Ports}, now); err != nil {
				return err
			}
		}
		if run != nil && run.Live() {
			_, err = applyStopRules(ctx, host, run, now)
		}
		return err
	case run.State == agent.AppStopped:
		return anorak_model.SetStoppedAppPorts(ctx, run, rep.Ports)
	}
	return nil
}

// windowRun is the latest of the runs that is the window's, nil when it had none: IDs are UUIDv7s.
func windowRun(runs []*anorak_model.AgentApp, window string) (latest *anorak_model.AgentApp) {
	for _, a := range runs {
		if a.Window == window && (latest == nil || a.ID > latest.ID) {
			latest = a
		}
	}
	return latest
}

// startTerminalRun gives the window its next run, the task's, ending the folder's runs before it, and reports whether it
// did: a stop rule or the app the task's agent runs, which a terminal's never stops, keeps things as they are.
func startTerminalRun(ctx context.Context, host *anorak_model.AgentRunner, task *anorak_model.AgentTask, rep *agent.AppReport, opening int64,
	runs func(context.Context) ([]*anorak_model.AgentApp, error), last *anorak_model.AgentApp, now timeutil.TimeStamp, touched map[int64]int64,
) (made bool, err error) {
	id, err := uuid.NewV7()
	if err != nil {
		return false, err
	}
	a := &anorak_model.AgentApp{
		ID: id.String(), OwnerID: task.OwnerID, RepoID: task.RepoID, TaskID: task.ID, TaskIndex: task.Index, DriverID: rep.Person, HostID: host.ID,
		Kind: rep.Kind, Source: agent.AppSourceTerminal, Window: rep.Window, Opening: opening, Path: "/", State: agent.AppRunning, Ports: rep.Ports,
		StartedUnix: now,
	}
	if reason, err := appStopRule(ctx, host, a, now); err != nil || reason != "" {
		return false, err
	}
	ended := map[int64]int64{}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		if reason, err := lockedAppStopRule(ctx, host, a, now); err != nil || reason != "" {
			return err
		}
		if live, err := anorak_model.LiveAgentAppsOfTask(ctx, task.ID, agent.AppSourceAgent); err != nil || len(live) > 0 {
			return err
		}
		all, err := runs(ctx) // again, now that the task is locked
		if err != nil {
			return err
		}
		if current := windowRun(all, rep.Window); (current == nil) != (last == nil) || current != nil && current.ID != last.ID {
			return nil // another server process was first
		}
		for _, old := range all {
			if !old.Live() && !old.Listens {
				continue
			}
			end := &agent.AppReport{State: agent.AppStopped, Reason: agent.AppStopTerminalMoved}
			if old.Window != rep.Window {
				if end, err = goneWindowReport(ctx, old); err != nil {
					return err
				}
			}
			if old, err = anorak_model.ApplyAppReport(ctx, old.ID, end, now); err != nil {
				return err
			}
			if old == nil {
				continue
			}
			if old.State == agent.AppStopped {
				if err := anorak_model.SetStoppedAppPorts(ctx, old, nil); err != nil { // not to open again there
					return err
				}
			}
			ended[old.TaskID] = old.RepoID
		}
		made = true
		return anorak_model.InsertAgentApp(ctx, a)
	})
	if err != nil || !made {
		return false, err
	}
	ended[a.TaskID] = a.RepoID
	maps.Copy(touched, ended)
	return true, nil
}

// folderAppTask is the task whose app the Terminal of the person's project folder runs: the one they last opened the
// Terminal from, else the one whose turn last used the folder; nil when that isn't an open task of theirs.
func folderAppTask(ctx context.Context, hostID, personID, repoID int64, opened *anorak_model.AgentFolderOpening) (*anorak_model.AgentTask, error) {
	theirs := func(id int64) (*anorak_model.AgentTask, error) {
		task, has, err := anorak_model.GetAgentTaskByID(ctx, id)
		if err != nil || !has || task.RepoID != repoID || task.DriverID != personID || task.NodeRunID != 0 ||
			task.WorkspaceMode != agent.WorkspaceProject || task.Archived || task.Status == agent.StatusDone {
			return nil, err
		}
		return task, nil
	}
	if opened != nil && opened.TaskID > 0 {
		if task, err := theirs(opened.TaskID); err != nil || task != nil {
			return task, err
		}
	}
	last, err := anorak_model.LastTaskInAgentFolder(ctx, hostID, repoID, personID)
	if err != nil {
		return nil, err
	}
	return theirs(last)
}

// goneWindowReport is how a terminal run whose window listens no more ended: moved with its project folder, whose window
// its host closes before another task's turn changes the folder, or by itself.
func goneWindowReport(ctx context.Context, a *anorak_model.AgentApp) (*agent.AppReport, error) {
	exited := &agent.AppReport{State: agent.AppExited}
	if a.Kind != agent.WorkspaceProjectFolder {
		return exited, nil
	}
	turns, err := anorak_model.AgentFolderTurns(ctx, a.HostID, a.RepoID, a.DriverID, folderTurnsRead)
	if err != nil {
		return nil, err
	}
	moved := &agent.AppReport{State: agent.AppStopped, Reason: agent.AppStopFolderMoved}
	var later int64 // the task of the turn after, since the run started
	for _, t := range turns {
		switch {
		case t.Refused():
			continue
		case later != 0 && t.TaskID != later:
			return moved, nil
		case t.CreatedUnix < a.StartedUnix:
			return exited, nil
		}
		later = t.TaskID
	}
	if later != 0 && len(turns) < folderTurnsRead { // the Terminal made the folder, for no task
		return moved, nil
	}
	return exited, nil
}

// NoteFolderTerminalOpened records that a person opened the Terminal of their project folder, from task or from none
// (nil), and gives the folder's app to the task that decides, at once rather than at the host's next heartbeat.
func NoteFolderTerminalOpened(ctx context.Context, host *anorak_model.AgentRunner, personID, repoID int64, task *anorak_model.AgentTask) error {
	var taskID int64
	if task != nil && task.DriverID == personID {
		taskID = task.ID
	}
	release, err := globallock.Lock(ctx, appsPersonLockKey(personID)) // a heartbeat may report another window meanwhile
	if err != nil {
		return err
	}
	defer release()
	if err := anorak_model.NoteAgentFolderOpened(ctx, personID, repoID, host.ID, taskID); err != nil {
		return err
	}
	runs, err := anorak_model.TerminalAppsOfFolder(ctx, host.ID, repoID, personID)
	if err != nil || len(runs) == 0 {
		return err
	}
	last := runs[len(runs)-1]
	if !last.Live() && !last.Listens || len(last.Ports) == 0 {
		return nil
	}
	touched := map[int64]int64{}
	err = terminalAppLocked(ctx, host, &agent.AppReport{
		Person: personID, Repo: repoID, Kind: agent.WorkspaceProjectFolder, Source: agent.AppSourceTerminal, State: agent.AppRunning,
		Ports: last.Ports, Window: last.Window,
	}, timeutil.TimeStampNow(), touched)
	for taskID, repoID := range touched {
		noteAppEvents(ctx, repoID, taskID)
	}
	return err
}
