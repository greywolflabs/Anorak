// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestAppReports takes an agent's app by its run and a terminal's by its window, and refuses shapes a host can't have.
func TestAppReports(t *testing.T) {
	const run = "01936b2e-8f00-7000-8000-000000000001"
	agentApp := AppReport{Run: run, Person: 2, Repo: 7, Kind: WorkspaceBuild, Task: 1, Source: AppSourceAgent, State: AppRunning, Ports: []int{3000, 5173}}
	stopped := agentApp
	stopped.State, stopped.Reason, stopped.Status, stopped.Ports, stopped.Ended = AppStopped, AppStopFolderMoved, "SIGTERM", nil, 1766100000
	terminal := AppReport{Person: 2, Repo: 7, Kind: WorkspaceProjectFolder, Source: AppSourceTerminal, State: AppRunning, Ports: []int{8080}, Window: "0123456789abcdef0123456789abcdef"}
	assert.NoError(t, ValidateApps([]AppReport{agentApp, stopped.withRun("01936b2e-8f00-7000-8000-000000000002"), terminal}))

	bad := map[string]func(a *AppReport){
		"unsorted ports":    func(a *AppReport) { a.Ports = []int{5173, 3000} },
		"a port twice":      func(a *AppReport) { a.Ports = []int{3000, 3000} },
		"port 0":            func(a *AppReport) { a.Ports = []int{0} },
		"nine ports":        func(a *AppReport) { a.Ports = []int{1, 2, 3, 4, 5, 6, 7, 8, 9} },
		"no run":            func(a *AppReport) { a.Run = "" },
		"a planning copy":   func(a *AppReport) { a.Kind = WorkspacePlan },
		"no task":           func(a *AppReport) { a.Task = 0 },
		"a reason running":  func(a *AppReport) { a.Reason = AppStopDriver },
		"a status running":  func(a *AppReport) { a.Status = "0" },
		"an unknown state":  func(a *AppReport) { a.State = "paused" },
		"an unknown source": func(a *AppReport) { a.Source = "other" },
		"an end running":    func(a *AppReport) { a.Ended = 1766100000 },
		"a window":          func(a *AppReport) { a.Window = terminal.Window },
	}
	for name, change := range bad {
		a := agentApp
		change(&a)
		assert.Error(t, a.Valid(), name)
	}
	s := stopped
	s.Reason = "bored"
	assert.Error(t, s.Valid(), "an unknown reason")
	s.Reason = ""
	assert.Error(t, s.Valid(), "stopped without a reason")
	s = stopped
	s.Ended = 0
	assert.Error(t, s.Valid(), "ended without its time")
	tr := terminal
	tr.Run = run
	assert.Error(t, tr.Valid(), "a terminal's app has no run")
	tr = terminal
	tr.Task = 1
	assert.Error(t, tr.Valid(), "a project folder's window has no task")
	tr = terminal
	tr.Ports = nil
	assert.Error(t, tr.Valid(), "reported only while it listens")
	tr = terminal
	tr.Window = ""
	assert.Error(t, tr.Valid(), "a terminal's app names its window's execution")
	assert.Error(t, ValidateApps([]AppReport{agentApp, agentApp}), "a run twice")
	assert.Error(t, ValidateApps([]AppReport{terminal, terminal}), "a window twice")
	assert.Error(t, ValidateApps(make([]AppReport, MaxAppReports+1)))
}

func (a AppReport) withRun(run string) AppReport {
	a.Run = run
	return a
}
