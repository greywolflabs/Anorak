// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
)

// ExtensionPreviews is a host whose admin lets it run tasks' apps between turns (docs/anorak/agents.md, "Preview"):
// it reports them in its heartbeat and stops the ones the server names. A server never asks a host without it.
const ExtensionPreviews = ExtensionCapabilityPrefix + "previews"

// AppState is where an app run stands on its host.
type AppState string

const (
	AppStarting AppState = "starting" // launched, no port listening yet (the expected one, when it named one)
	AppRunning  AppState = "running"
	AppStopping AppState = "stopping" // asked to stop, not ended yet
	AppExited   AppState = "exited"   // ended by itself with status 0
	AppCrashed  AppState = "crashed"  // ended by itself otherwise
	AppStopped  AppState = "stopped"  // ended because it was stopped, with the reason
)

// Ended reports whether the run is over.
func (s AppState) Ended() bool { return s == AppExited || s == AppCrashed || s == AppStopped }

// AppStopReason is why an app run was stopped.
type AppStopReason string

const (
	AppStopDriver        AppStopReason = "driver"
	AppStopAgent         AppStopReason = "agent"
	AppStopCompleted     AppStopReason = "completed"
	AppStopArchived      AppStopReason = "archived"
	AppStopIdle          AppStopReason = "idle"
	AppStopTakeover      AppStopReason = "takeover"
	AppStopFolderMoved   AppStopReason = "folder_moved"   // the host's: a turn moved the folder
	AppStopFolderRemoved AppStopReason = "folder_removed" // the host's: a save, removal or clear takes the folder
	AppStopAccessRevoked AppStopReason = "access_revoked"
	AppStopHostGone      AppStopReason = "host_gone"
	AppStopSwitchedOff   AppStopReason = "switched_off"
	AppStopHostStopped   AppStopReason = "host_stopped" // the host's: its program stopped, or restarted while the app ran
	// AppStopTerminalMoved is a shared project folder's terminal app shown in another task since: its driver opened the
	// Terminal from there. The app runs on.
	AppStopTerminalMoved AppStopReason = "terminal_moved"
)

var appStopReasons = []AppStopReason{
	AppStopDriver, AppStopAgent, AppStopCompleted, AppStopArchived, AppStopIdle, AppStopTakeover, AppStopFolderMoved,
	AppStopFolderRemoved, AppStopAccessRevoked, AppStopHostGone, AppStopSwitchedOff, AppStopHostStopped, AppStopTerminalMoved,
}

// Valid reports whether the reason is one the protocol knows.
func (r AppStopReason) Valid() bool { return slices.Contains(appStopReasons, r) }

// AppSource is who started an app: the host, for the agent, or the driver by hand in the task's terminal window.
type AppSource string

const (
	AppSourceAgent    AppSource = "agent"
	AppSourceTerminal AppSource = "terminal"
)

const (
	// MaxAppReports bounds a heartbeat's apps, which a host with more sends in turns, and so the answer's stops.
	MaxAppReports = 64
	// MaxAppPorts bounds the ports reported for one app.
	MaxAppPorts = 8
	// MaxReservedPorts bounds the server's own ports it names to a host.
	MaxReservedPorts = 64
)

// AppReport is one of a host's app runs in its heartbeat. An agent's app is named by its run, which the server made;
// a terminal app has none and is named by its window (person, repo, kind, task) and the window's execution, whose run
// the server keeps. An ended run is reported until a StopApps answering a heartbeat that reported it ended names it.
type AppReport struct {
	Run    string        `json:"run,omitzero"`
	Person int64         `json:"person"`
	Repo   int64         `json:"repo"`
	Kind   WorkspaceKind `json:"kind"`
	Task   int64         `json:"task"` // the task whose app it is, also in a project folder
	Source AppSource     `json:"source"`
	State  AppState      `json:"state"`
	Ports  []int         `json:"ports,omitzero"`  // ascending, at most MaxAppPorts
	Status string        `json:"status,omitzero"` // an ended run's exit status or its signal's name, when known
	Reason AppStopReason `json:"reason,omitzero"` // a stopped run's
	Ended  int64         `json:"ended,omitzero"`  // when an ended run ended, in Unix seconds
	Window string        `json:"window,omitzero"` // a terminal app's window's execution: a reopened window has another
}

var (
	errAppReport = errors.New("an app report the host can't have")
	appWindowRe  = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Valid checks a report's shape.
func (a *AppReport) Valid() error {
	switch {
	case a.Person <= 0 || a.Repo <= 0 || a.Kind != WorkspaceBuild && a.Kind != WorkspaceProjectFolder:
	case len(a.Ports) > MaxAppPorts || !slices.IsSorted(a.Ports) || slices.ContainsFunc(a.Ports, func(p int) bool { return p < 1 || p > 65535 }) || len(slices.Compact(slices.Clone(a.Ports))) != len(a.Ports):
	case a.Source == AppSourceAgent && a.Task > 0 && ValidID(a.Run) && validAppState(a.State) && (a.State == AppStopped) == (a.Reason != "") && (a.Reason == "" || a.Reason.Valid()) && (a.Status == "" || a.State.Ended()) && len(a.Status) <= 16 && (a.Ended > 0) == a.State.Ended() && a.Window == "":
		return nil
	case a.Source == AppSourceTerminal && a.Run == "" && a.State == AppRunning && len(a.Ports) > 0 && a.Status == "" && a.Reason == "" && a.Ended == 0 && appWindowRe.MatchString(a.Window):
		// named by its window: a project folder's, task 0, or a task's build folder's
		if (TerminalWindowReport{Person: a.Person, Repo: a.Repo, Kind: a.Kind, Task: a.Task}).Valid() {
			return nil
		}
	}
	return errAppReport
}

func validAppState(s AppState) bool {
	return slices.Contains([]AppState{AppStarting, AppRunning, AppStopping, AppExited, AppCrashed, AppStopped}, s)
}

// AppStop is an app run the server tells its host to stop, or, once the host reported it ended, to forget.
type AppStop struct {
	Run    string        `json:"run"`
	Reason AppStopReason `json:"reason"`
}

// ValidateApps checks a heartbeat's apps: within MaxAppReports, each valid, each run and window once.
func ValidateApps(apps []AppReport) error {
	if len(apps) > MaxAppReports {
		return fmt.Errorf("more than %d apps", MaxAppReports)
	}
	seen := map[string]bool{}
	for i := range apps {
		if err := apps[i].Valid(); err != nil {
			return err
		}
		id := apps[i].Run + apps[i].Window // one of them
		if seen[id] {
			return fmt.Errorf("the app %s twice", id)
		}
		seen[id] = true
	}
	return nil
}
