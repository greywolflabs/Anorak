// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The agent's app tools (docs/anorak/agents.md, "The tools"): an app started with a plain command ends with the turn,
// so the agent asks the host to keep one running for the driver's Preview. start_app asks the server for the run
// (under its card), the host starts it, waits for its port and tells the server how it stands; app_status and stop_app
// read and end the task's own app.

// AppView is a task's app run on the host, as the tools show it.
type AppView struct {
	Run    string
	State  agent.AppState
	Ports  []int
	Status string
	Reason agent.AppStopReason
	Ended  int64
	Exec   string // the host's own name of its execution, never sent
}

// TaskApps is a sandbox that starts and stops the lease's task's app for the agent's tools.
type TaskApps interface {
	StartTaskApp(ctx context.Context, lease *agent.Lease, run string, req agent.AppStartRequest) error
	TaskApp(ctx context.Context, lease *agent.Lease) (*AppView, error)
	WaitTaskApp(ctx context.Context, lease *agent.Lease, run string) (*AppView, error)
	StopTaskApp(ctx context.Context, lease *agent.Lease, run string, reason agent.AppStopReason) (*AppView, error)
	TaskAppOutput(ctx context.Context, lease *agent.Lease, v *AppView) ([]byte, error)
}

// appCalls are the app tools' calls: the server's through the lease, the host's through its sandbox.
type appCalls struct {
	cardCalls
	apps   TaskApps
	lease  *agent.Lease
	report func(ctx context.Context, run string, rep agent.AppReport) (*agent.AppReportAnswer, error)
	status func(ctx context.Context) (*agent.AppStatusAnswer, error)
	redact func(string) string
}

const (
	appWaitDefault = 60 * time.Second
	appWaitMax     = 120 * time.Second
	appStartLines  = 40
	appStatusLines = 200
)

const startAppDescription = "Starts the task's web app on the agent host and keeps it running after your turn, for the person to see live in the task's Preview. A server you start with a plain shell command ends with your turn; use this instead. Give the program and its arguments as a list (no shell unless you name one, such as [\"sh\", \"-c\", \"...\"]), the folder inside your checkout it runs in, and the port it listens on, on localhost, when you know it (pass the flag your tool needs: nothing sets PORT). It answers once the port listens, with the app's last lines of output, or that it exited. The task runs one app at a time: stop it first to start another."

// appTools offers start_app, app_status and stop_app when the server takes the task's app and the host's sandbox runs
// apps.
func appTools(lease *agent.Lease, c appCalls) []Tool {
	if !lease.AppTools || c.apps == nil {
		return nil
	}
	return []Tool{{
		Name:        agent.ToolStartApp,
		Card:        c.card(agent.ToolStartApp, nil),
		Description: startAppDescription,
		InputSchema: json.Value(`{"type":"object","properties":{"command":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":256,"description":"the program and its arguments, such as [\"npm\",\"run\",\"dev\",\"--\",\"--port\",\"5173\"]"},"dir":{"type":"string","description":"the folder it runs in, relative to your checkout's top folder; the top folder when left out"},"port":{"type":"integer","minimum":1,"maximum":65535,"description":"the port it listens on, when you know it; without it, the first port it listens on"},"path":{"type":"string","description":"the page the person sees first, such as /settings"},"wait":{"type":"integer","minimum":1,"maximum":120,"description":"how many seconds to wait for it to listen, 60 when left out"}},"required":["command"],"additionalProperties":false}`),
		Call:        c.startApp,
	}, {
		Name:        agent.ToolAppStatus,
		Description: "Tells how the task's app stands: running and on which ports, or how it ended, when someone last looked at it, and its last lines of output, to read why it crashed.",
		InputSchema: json.Value(`{"type":"object","properties":{},"additionalProperties":false}`),
		Call:        c.appStatus,
	}, {
		Name:        agent.ToolStopApp,
		Description: "Stops the task's app, which start_app started, and waits until it ended.",
		InputSchema: json.Value(`{"type":"object","properties":{},"additionalProperties":false}`),
		Call:        c.stopApp,
	}}
}

func (c appCalls) startApp(ctx context.Context, input json.Value) (string, error) {
	var in struct {
		agent.AppStartRequest
		Wait int `json:"wait"`
	}
	_ = json.Unmarshal(input, &in) // its card read it
	req, err := cardRequest(ctx)
	if err != nil {
		return "", err
	}
	var answer agent.AppStartAnswer
	if err := c.send(ctx, req, 0, nil, &answer); err != nil {
		return "", appErr(err)
	}
	var start agent.AppStartRequest // the request the card pinned, which the server took
	if json.Unmarshal(req.Body, &start) != nil {
		return "", errNotApproved
	}
	if answer.Running {
		return fmt.Sprintf("The task's app runs already (%s). Stop it with stop_app first to start another.", portsWords(answer.Ports)), nil
	}
	if err := c.apps.StartTaskApp(ctx, c.lease, answer.Run, start); err != nil {
		v := &AppView{Run: answer.Run, State: agent.AppCrashed, Status: "not started", Ended: time.Now().Unix()}
		if _, rerr := c.tell(ctx, v); rerr != nil {
			return "", errors.Join(appStartErr(err), rerr)
		}
		return "", appStartErr(err)
	}
	wait := appWaitDefault
	if in.Wait > 0 {
		wait = min(time.Duration(in.Wait)*time.Second, appWaitMax)
	}
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	v, err := c.apps.WaitTaskApp(waitCtx, c.lease, answer.Run)
	cancel()
	if err != nil || v == nil || v.Run != answer.Run {
		return "", cmp.Or(err, errors.New("the app's run went from the host"))
	}
	stop, err := c.tell(ctx, v)
	if err != nil {
		return "", err
	}
	if stop != "" {
		if _, err := c.apps.StopTaskApp(ctx, c.lease, v.Run, stop); err != nil {
			return "", err
		}
		return "The app was stopped right away: " + stopWords(stop) + ".", nil
	}
	tail := c.output(ctx, v, appStartLines)
	switch {
	case v.State == agent.AppRunning:
		return "The app is up, " + portsWords(v.Ports) + ". It keeps running after this turn, and the person sees it in the task's Preview." + tail, nil
	case v.State.Ended():
		return "The app ended before it listened, " + endWords(v) + "." + tail, nil
	}
	return fmt.Sprintf("Nothing listened within %s; the app keeps running. Check it with app_status.", wait) + tail, nil
}

func (c appCalls) appStatus(ctx context.Context, _ json.Value) (string, error) {
	s, err := c.status(ctx)
	if err != nil {
		return "", appErr(err)
	}
	if s.Run == "" {
		return "The task has no app. Start one with start_app.", nil
	}
	var b strings.Builder
	switch {
	case s.Source == agent.AppSourceTerminal:
		b.WriteString("An app the person started in the task's terminal, " + portsWords(s.Ports) + ".")
	case s.State == agent.AppRunning:
		b.WriteString("The app is running, " + portsWords(s.Ports) + ".")
	case s.State == agent.AppStarting:
		b.WriteString("The app started and listens on no port yet.")
	case s.State == agent.AppStopping:
		b.WriteString("The app is being stopped.")
	default:
		b.WriteString("The app ended, " + endWords(&AppView{State: s.State, Status: s.Status, Reason: s.Reason}) + ".")
	}
	if s.Looked > 0 {
		fmt.Fprintf(&b, " The person last looked at it %s ago.", time.Since(time.Unix(s.Looked, 0)).Round(time.Minute))
	} else if s.State == agent.AppRunning {
		b.WriteString(" Nobody looked at it yet.")
	}
	if s.Source == agent.AppSourceAgent {
		if v, err := c.apps.TaskApp(ctx, c.lease); err == nil && v != nil && v.Run == s.Run {
			b.WriteString(c.output(ctx, v, appStatusLines))
		}
	}
	return b.String(), nil
}

func (c appCalls) stopApp(ctx context.Context, _ json.Value) (string, error) {
	v, err := c.apps.TaskApp(ctx, c.lease)
	if err != nil {
		return "", err
	}
	if v == nil || v.State.Ended() {
		return "The task's app isn't running.", nil
	}
	if v, err = c.apps.StopTaskApp(ctx, c.lease, v.Run, agent.AppStopAgent); err != nil {
		return "", err
	}
	if _, err := c.tell(ctx, v); err != nil {
		return "", err
	}
	return "The app stopped.", nil
}

// tell reports the run to the server, and answers the stop the server wants, if any.
func (c appCalls) tell(ctx context.Context, v *AppView) (agent.AppStopReason, error) {
	rep := agent.AppReport{State: v.State, Ports: v.Ports, Status: v.Status, Reason: v.Reason, Ended: v.Ended}
	if !v.State.Ended() {
		rep.Status, rep.Reason, rep.Ended = "", "", 0
	} else if rep.Ended == 0 {
		rep.Ended = time.Now().Unix()
	}
	if v.State != agent.AppStopped {
		rep.Reason = ""
	}
	answer, err := c.report(ctx, v.Run, rep)
	if err != nil {
		return "", appErr(err)
	}
	return answer.Stop, nil
}

// output is the run's last lines of output, redacted, as a block to append to an answer; empty when there is none.
func (c appCalls) output(ctx context.Context, v *AppView, lines int) string {
	b, err := c.apps.TaskAppOutput(ctx, c.lease, v)
	if err != nil || len(b) == 0 {
		return ""
	}
	text := strings.TrimRight(agent.PlainOutput(b), "\n")
	all := strings.Split(text, "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return "\n\nIts last lines of output:\n" + c.redact(strings.Join(all, "\n"))
}

func portsWords(ports []int) string {
	if len(ports) == 0 {
		return "listening on no port"
	}
	words := make([]string, len(ports))
	for i, p := range ports {
		words[i] = strconv.Itoa(p)
	}
	if len(ports) == 1 {
		return "on port " + words[0]
	}
	return "on ports " + strings.Join(words, ", ")
}

// stopWords says why the server stopped an app, in words for the model.
func stopWords(reason agent.AppStopReason) string {
	switch reason {
	case agent.AppStopDriver, agent.AppStopTakeover:
		return "the task has another driver now"
	case agent.AppStopCompleted:
		return "the task is completed"
	case agent.AppStopArchived:
		return "the task is archived"
	case agent.AppStopIdle:
		return "nobody looked at it for a while"
	case agent.AppStopHostGone:
		return "this agent host is being retired"
	case agent.AppStopSwitchedOff:
		return "Preview is switched off"
	case agent.AppStopAccessRevoked:
		return "this turn may no longer run the task's app"
	}
	return "the server stopped it (" + string(reason) + ")"
}

func endWords(v *AppView) string {
	switch v.State {
	case agent.AppExited:
		return "exiting with status 0"
	case agent.AppStopped:
		return "stopped (" + string(cmp.Or(v.Reason, agent.AppStopHostStopped)) + ")"
	}
	if strings.HasPrefix(v.Status, "SIG") {
		return "killed by " + v.Status
	}
	return "crashing with status " + cmp.Or(v.Status, "unknown")
}

// appStartErr says why the host didn't start the app, in words for the model.
func appStartErr(err error) error {
	switch {
	case errors.Is(err, ErrWorkspaceHeld):
		return errors.New("the app didn't start: the task's folder is busy (a save or a change of its folder): try again in a moment")
	case errors.Is(err, ErrAppLimit):
		return errors.New("the app didn't start: the agent host runs as many apps as its admin allows")
	case errors.Is(err, ErrAppRunning):
		return errors.New("the app didn't start: an app runs in this folder already; stop it with stop_app first")
	}
	return fmt.Errorf("the app didn't start: %w", err)
}

// appErr says why the server refused, in its words, without its address.
func appErr(err error) error {
	e, refused := errors.AsType[*APIError](err)
	switch {
	case refused && e.Status == http.StatusNotFound && e.Code == "http":
		return errOlderServer
	case IsFenced(err), errors.Is(err, errNoSuchAttempt):
		return errors.New("the turn's lease has ended")
	case refused && e.Status < 500:
		return errors.New(cmp.Or(e.Message, "the server refused it"))
	}
	return errors.New("the server can't be reached now; try again later")
}
