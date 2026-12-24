// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
)

// A task's app (docs/anorak/agents.md, "Preview") is an execution of its own on the workspace's record, as the
// terminal window is: started by the host for the task, never one of its turns' executions, so it outlives them and
// never holds one back, and ended before anything moves, saves or removes the folder.

// AppRun is the app run a workspace's record keeps, written before its launcher starts, and kept once it ended, with
// how and its output, until the record goes or two runs replaced it. It is reported until the server confirms it.
type AppRun struct {
	Run     string              `json:"run"`  // the server's ID
	Exec    string              `json:"exec"` // its execution, whose lock says its processes may still run
	Task    int64               `json:"task"` // whose app it is, also in a project folder
	Dir     string              `json:"dir"`  // relative to the folder
	Command []string            `json:"command"`
	Port    int                 `json:"port,omitempty"` // the one the agent expects, 0 for any
	Started int64               `json:"started"`
	State   agent.AppState      `json:"state"`
	Status  string              `json:"status,omitempty"`
	Reason  agent.AppStopReason `json:"reason,omitempty"`
	Ended   int64               `json:"ended,omitempty"`
	// Confirmed is an ended run the server confirmed, answering a heartbeat that reported it ended.
	Confirmed bool `json:"confirmed,omitempty"`
}

// AppRunRequest is what app-run runs: a command in a folder of a workspace.
type AppRunRequest struct {
	Repo    int64               `json:"repo"`
	Kind    agent.WorkspaceKind `json:"kind"`
	Task    int64               `json:"task,omitempty"` // the folder's: 0 for a project folder
	Dir     string              `json:"dir"`
	Command []string            `json:"command"`
	Exec    string              `json:"exec"`
}

// appStopGrace is how long a stopped app's processes get to end after SIGTERM before they're killed.
var appStopGrace = 10 * time.Second

// maxAppCommand bounds an app's command, its program and arguments together.
const maxAppCommand = 32 * 1024

var errAppFolder = errors.New("an app runs in a task's build folder or a project folder")

func checkApp(command []string, dir string) error {
	size := 0
	for _, a := range command {
		size += len(a) + 1
	}
	if len(command) == 0 || command[0] == "" || size > maxAppCommand || slices.ContainsFunc(command, func(a string) bool { return strings.ContainsRune(a, 0) }) {
		return errors.New("an app's command is a program and its arguments, at most 32 KiB")
	}
	if !filepath.IsLocal(dir) {
		return errors.New("an app's folder is inside the workspace")
	}
	return nil
}

// appLine is one line app-run writes to the runner.
type appLine struct {
	Type   string `json:"type"`
	Ports  []int  `json:"ports,omitempty"`
	Status string `json:"status,omitempty"`
	ID     int64  `json:"id,omitempty"` // a proof's
	OK     bool   `json:"ok,omitempty"` // a proof's
}

const (
	appLineStarted = "started"
	appLinePorts   = "ports"
	appLineEnded   = "ended"
	appLineProof   = "proof"
)

// proofRequest asks the launcher holding an app's processes, which runs as the person and so can read them, whether
// one of them holds the accepted socket of a connection the runner made (decision B): App is the app's side of it,
// Peer the runner's. To terminal-server, Window names the window whose processes are the app. Until, in Unix
// milliseconds, is when the runner stops waiting for the answer.
type proofRequest struct {
	ID     int64  `json:"id"`
	App    string `json:"app"`
	Peer   string `json:"peer"`
	Window string `json:"window,omitempty"`
	Until  int64  `json:"until"`
}

// maxProofLine bounds a proof request's line.
const maxProofLine = 1024

// proofWithin is how long a proof looks for the accepted socket after the connection: the app has that long to accept
// it. proofMargin is how much longer the runner waits for the launcher's answer.
var proofWithin, proofMargin = time.Second, 500 * time.Millisecond

// proofAnswer is a launcher's answer to a proof request; terminal-server writes it as {"proof":...}.
type proofAnswer struct {
	ID int64 `json:"id"`
	OK bool  `json:"ok"`
}

// TerminalPorts are the ports the processes of a terminal window listen on, as terminal-server finds them.
type TerminalPorts struct {
	Repo   int64  `json:"repo"`
	Window string `json:"window"`
	Exec   string `json:"exec"` // the execution the window's launcher was started for
	Ports  []int  `json:"ports"`
}

// terminalPortsLine is one line terminal-server writes after "ready": every window that listens on a port, or, with
// Proof, the answer to a proof request.
type terminalPortsLine struct {
	Windows []TerminalPorts `json:"windows"`
	Proof   *proofAnswer    `json:"proof,omitzero"`
}
