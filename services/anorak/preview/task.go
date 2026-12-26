// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"context"
	"errors"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"
)

// TaskPreview is what the task page's Preview tab needs to know of the switches: nil when Preview is off for the
// instance or the task can have none (a pipeline's agent node), which shows no tab at all.
type TaskPreview struct {
	Off  string `json:"off,omitempty"`  // "repo": off for the repository; "host": the driver's agent host doesn't run apps
	Idle int    `json:"idle,omitempty"` // the minutes nobody has to look at an app before it is stopped
	// Reopen is the port of an app in the asking driver's Terminal whose preview a stop rule closed, which they may open
	// again: 0 for none, and while the task has an app running.
	Reopen int `json:"reopen,omitempty"`
	// RealPage says the server has a preview domain, so the driver may switch the picture for the app's real page.
	RealPage bool `json:"real_page,omitempty"`
}

// PageState says whether the task page shows the Preview tab, and why it shows nothing to open. Only a host known not to
// run apps is "off": an offline host, or none the driver may use now, gets host_unreachable from the pass, which can
// pass.
func PageState(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, task *anorak_model.AgentTask) (*TaskPreview, error) {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil || !instance.PreviewsOn() || task.NodeRunID != 0 {
		return nil, err
	}
	rs, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	if rs.PreviewsOff {
		return &TaskPreview{Off: "repo"}, nil
	}
	host, err := anorak_service.RepoAgentHostFor(ctx, repo, task.DriverID)
	if err != nil {
		return nil, err
	}
	if host != nil && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPreviews) {
		return &TaskPreview{Off: "host"}, nil
	}
	p := &TaskPreview{Idle: int(setting.AnorakAgents.PreviewIdle.Minutes()), RealPage: DomainMode()}
	if doer != nil && doer.ID == task.DriverID && !task.Archived && task.Status != agent.StatusDone && (task.App == nil || task.App.State.Ended()) {
		app, err := anorak_model.StoppedTerminalApp(ctx, task.ID, doer.ID)
		if err != nil {
			return nil, err
		}
		if app != nil {
			p.Reopen = app.Ports[0]
		}
	}
	return p, nil
}

// StopForDriver has the task's agent app stop because its driver chose Stop the app: the host is told in the answer
// to its next heartbeat, as for a takeover. A terminal's app is stopped in the terminal, so it is no_app here.
func StopForDriver(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, run string) (string, error) {
	if may, err := driverMay(ctx, doer, perm, repo, task); err != nil || !may {
		return CodeNotAllowed, err
	}
	stopped, err := anorak_model.StopAgentApp(ctx, task.ID, run, agent.AppSourceAgent, agent.AppStopDriver)
	if err != nil || !stopped {
		return CodeNoApp, err
	}
	return "", nil
}

// ReopenForDriver opens the preview of the app in the driver's Terminal again after a stop rule closed it (decision K).
func ReopenForDriver(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) (string, error) {
	if may, err := driverMay(ctx, doer, perm, repo, task); err != nil || !may {
		return CodeNotAllowed, err
	}
	if host, serves, err := hostServes(ctx, repo, doer.ID, 0); err != nil || !serves {
		return CodeHostUnreachable, err
	} else if up, err := hostReachable(ctx, host.ID); err != nil || !up {
		return CodeHostUnreachable, err
	}
	switch err := anorak_service.ReopenTerminalApp(ctx, task.ID, doer.ID); {
	case errors.Is(err, anorak_service.ErrNoStoppedApp):
		return CodeNoApp, nil
	case errors.Is(err, anorak_service.ErrTooManyApps):
		return CodeTooManyApps, nil
	default:
		return "", err
	}
}

// maxOutputLine bounds a line of the crash message's output, in characters.
const maxOutputLine = 1000

// ReadOutput is what the agent host kept of an app run's output, redacted there, or its last lines: for the driver who
// ran it alone, asked of the host now and kept nowhere here (decision I).
func ReadOutput(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask, run string, lines int) (output, code string, err error) {
	if may, err := driverMay(ctx, doer, perm, repo, task); err != nil || !may {
		return "", CodeNotAllowed, err
	}
	app, err := anorak_model.GetAgentApp(ctx, run)
	if err != nil || app == nil || app.TaskID != task.ID || app.DriverID != doer.ID || app.Source != agent.AppSourceAgent {
		return "", CodeNoApp, err
	}
	if _, serves, err := hostServes(ctx, repo, doer.ID, app.HostID); err != nil || !serves {
		return "", CodeHostUnreachable, err
	}
	if output, err = anorak_service.ReadAppOutput(ctx, app.HostID, run, agent.MaxAppOutput); err != nil {
		code := dialCode(err)
		log.Info("preview: the output of run %s wasn't read: %s", run, code)
		return "", code, nil
	}
	if lines > 0 {
		output = lastLines(output, lines)
	}
	return output, "", nil
}

func lastLines(output string, n int) string {
	lines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	lines = lines[max(0, len(lines)-n):]
	for i, l := range lines {
		if r := []rune(l); len(r) > maxOutputLine {
			lines[i] = string(r[:maxOutputLine]) + "…"
		}
	}
	return strings.Join(lines, "\n")
}

// NoteLooking keeps the task's running app from the idle rule while its driver has the Preview tab open and visible
// (decision J), which the tab says a few times a minute, and tells the tab when the app's agent host can't be reached.
func NoteLooking(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) (string, error) {
	if may, err := driverMay(ctx, doer, perm, repo, task); err != nil || !may {
		return CodeNotAllowed, err
	}
	app, err := anorak_model.LiveAgentAppOfTask(ctx, task.ID)
	if err != nil || app == nil || app.State != agent.AppRunning || app.DriverID != doer.ID {
		return CodeNoApp, err
	}
	noteLooked(ctx, app.ID)
	if up, err := hostReachable(ctx, app.HostID); err != nil || !up {
		return CodeHostUnreachable, err
	}
	return "", nil
}
