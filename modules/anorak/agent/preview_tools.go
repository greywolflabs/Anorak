// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// The agent's app tools and the journal kinds of an app run (docs/anorak/agents.md, "The tools", "Preview journal
// kinds"): start_app asks the server for a run under the lease (POST /leases/<attempt>/apps), the host starts it and
// reports it (POST /leases/<attempt>/apps/<run>), and the server writes what the task's journal says of it.

const (
	ToolStartApp  = "start_app"
	ToolAppStatus = "app_status"
	ToolStopApp   = "stop_app"
)

// ServerGranted are the runner tools whose "Always for this task" the server keeps, per the request their card pins,
// rather than the runner's grants, which never cover them.
var ServerGranted = map[string]bool{ToolStartApp: true}

// ToolOptions are the answers a runner tool's card offers.
func ToolOptions(tool string) []ApprovalDecision {
	if ServerGranted[strings.TrimPrefix(tool, "mcp__anorak__")] {
		return []ApprovalDecision{AllowOnce, AllowTask, Deny}
	}
	return []ApprovalDecision{AllowOnce, Deny}
}

// Extension kinds of an app run, written by the server alone, actor system.
const (
	KindPreviewStarted Kind = ExtensionPrefix + "preview.started"
	KindPreviewPorts   Kind = ExtensionPrefix + "preview.ports"
	KindPreviewStopped Kind = ExtensionPrefix + "preview.stopped"
	KindPreviewCrashed Kind = ExtensionPrefix + "preview.crashed"
)

const (
	// MaxAppsPerPerson bounds the apps one person runs across every host (decision E).
	MaxAppsPerPerson = 4
	// MaxAppPath bounds the page a started app opens first.
	MaxAppPath = 512
	// MaxAppCommand bounds an app's command, its program and arguments together.
	MaxAppCommand = 32 * 1024
	// MaxAppArgs bounds how many words an app's command has.
	MaxAppArgs = 256
)

// AppStopExited is how x.preview.stopped says an app ended by itself with status 0; a host never reports it as a reason.
const AppStopExited AppStopReason = "exited"

// PreviewStarted says an app run listens: the first ports it was seen on, the page to open first, who started it, and
// the driver it runs as, so a run that outlived its driver never shows as the task's app.
type PreviewStarted struct {
	Run    string    `json:"run"`
	Ports  []int     `json:"ports"`
	Path   string    `json:"path"`
	Source AppSource `json:"source"`
	Driver int64     `json:"driver"`
}

// PreviewPorts says the run listens on other ports now, or on none for the moment (a dev server restarting).
type PreviewPorts struct {
	Run   string `json:"run"`
	Ports []int  `json:"ports"`
}

// PreviewStopped says the run ended because it was stopped, or by itself with status 0 (AppStopExited).
type PreviewStopped struct {
	Run    string        `json:"run"`
	Reason AppStopReason `json:"reason"`
}

// PreviewCrashed says the run ended by itself, with its exit status or signal.
type PreviewCrashed struct {
	Run    string `json:"run"`
	Status string `json:"status"`
}

var appStatusRe = regexp.MustCompile(`^(-?[0-9]{1,3}|SIG[A-Z0-9]{1,12}|lost|not started)$`)

// ValidAppStatus reports whether s is an exit status, a signal's name, or how the host says a run was lost or never
// started: never free text.
func ValidAppStatus(s string) bool { return appStatusRe.MatchString(s) }

// ValidAppPath reports whether p is a page of the app's own: a path, no scheme or host, no control characters.
func ValidAppPath(p string) bool {
	return strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.HasPrefix(p, `/\`) && len(p) <= MaxAppPath &&
		!strings.ContainsFunc(p, unicode.IsControl)
}

// ValidAppPorts reports whether ports are ascending, distinct, within MaxAppPorts and real ports.
func ValidAppPorts(ports []int) bool {
	return len(ports) <= MaxAppPorts && slices.IsSorted(ports) && len(slices.Compact(slices.Clone(ports))) == len(ports) &&
		!slices.ContainsFunc(ports, func(p int) bool { return p < 1 || p > 65535 })
}

// Valid checks the event's data.
func (d *PreviewStarted) Valid() bool {
	return ValidID(d.Run) && len(d.Ports) > 0 && ValidAppPorts(d.Ports) && ValidAppPath(d.Path) &&
		(d.Source == AppSourceAgent || d.Source == AppSourceTerminal) && d.Driver > 0
}

// Valid checks the event's data.
func (d *PreviewPorts) Valid() bool { return ValidID(d.Run) && ValidAppPorts(d.Ports) }

// Valid checks the event's data.
func (d *PreviewStopped) Valid() bool {
	return ValidID(d.Run) && (d.Reason.Valid() || d.Reason == AppStopExited)
}

// Valid checks the event's data.
func (d *PreviewCrashed) Valid() bool { return ValidID(d.Run) && ValidAppStatus(d.Status) }

// AppStartRequest is start_app's request, as its card pins it: the program and its arguments, the folder inside the
// task's (or project) folder, the port the agent expects (0 for any) and the page to open first.
type AppStartRequest struct {
	Command []string `json:"command"`
	Dir     string   `json:"dir,omitzero"`
	Port    int      `json:"port,omitzero"`
	Path    string   `json:"path,omitzero"`
}

// Check refuses a request the host couldn't start.
func (r *AppStartRequest) Check() string {
	size := 0
	for _, a := range r.Command {
		size += len(a) + 1
	}
	switch {
	case len(r.Command) == 0 || r.Command[0] == "" || len(r.Command) > MaxAppArgs || size > MaxAppCommand ||
		slices.ContainsFunc(r.Command, func(a string) bool { return strings.ContainsRune(a, 0) }):
		return "command is the program and its arguments as a list, at most 256 words and 32 KiB"
	case r.Port < 0 || r.Port > 65535:
		return "port is a port number, 1-65535"
	case r.Path != "" && !ValidAppPath(r.Path):
		return "path is a page of the app's own, such as /settings: starting with /, at most 512 bytes"
	case r.Dir != "" && !validAppDir(r.Dir):
		return "dir is a folder inside the task's folder, relative to it"
	}
	return ""
}

func validAppDir(dir string) bool {
	if strings.HasPrefix(dir, "/") || strings.ContainsRune(dir, 0) || strings.ContainsRune(dir, '\\') || len(dir) > 4096 {
		return false
	}
	for part := range strings.SplitSeq(dir, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// AppStartAnswer is the run the server made for a start, or, with Running, the task's app that runs already.
type AppStartAnswer struct {
	Run     string   `json:"run"`
	State   AppState `json:"state"`
	Ports   []int    `json:"ports,omitzero"`
	Running bool     `json:"running,omitzero"`
}

// AppReportAnswer answers a host's report on a run: Stop, when the server wants it stopped (a takeover since).
type AppReportAnswer struct {
	State AppState      `json:"state"`
	Stop  AppStopReason `json:"stop,omitzero"`
}

// AppStatusAnswer is the task's current app run as the server has it, or its latest one, with no Run when it had
// none.
type AppStatusAnswer struct {
	Run     string        `json:"run,omitzero"`
	State   AppState      `json:"state,omitzero"`
	Ports   []int         `json:"ports,omitzero"`
	Source  AppSource     `json:"source,omitzero"`
	Started int64         `json:"started,omitzero"`
	Looked  int64         `json:"looked,omitzero"` // when the driver last looked at it, 0 never
	Reason  AppStopReason `json:"reason,omitzero"`
	Status  string        `json:"status,omitzero"`
}

// TaskApp is the task's app as its journal says: the latest run started for its current driver, running or how it
// ended.
type TaskApp struct {
	Run    string        `json:"run"`
	State  AppState      `json:"state"`          // running, stopped, exited or crashed
	Ports  []int         `json:"ports,omitzero"` // an ended run's are its last
	Path   string        `json:"path,omitzero"`
	Source AppSource     `json:"source"`
	Reason AppStopReason `json:"reason,omitzero"` // a stopped run's
	Status string        `json:"status,omitzero"` // a crashed run's
	Ended  int64         `json:"ended,omitzero"`  // when the journal took an ended run's end, in Unix seconds
}
