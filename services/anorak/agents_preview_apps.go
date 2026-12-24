// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
)

// PreviewsAllowed reports whether every switch lets a repo's drivers see their tasks' apps on a host
// (docs/anorak/agents.md, "The switches"): the instance's, the repo's, and the host listing ext:previews. Each call
// reads them afresh.
func PreviewsAllowed(ctx context.Context, repo *repo_model.Repository, host *anorak_model.AgentRunner) (bool, error) {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil || !instance.PreviewsOn() {
		return false, err
	}
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil || s.PreviewsOff {
		return false, err
	}
	return host != nil && slices.Contains(host.Capabilities.Extensions, agent.ExtensionPreviews), nil
}

// appRulesQuiet is how long after its start a server judges neither how long nobody looked at an app nor how long a host
// said nothing: both may be its own outage.
const appRulesQuiet = 5 * time.Minute

func appRulesAwake(now timeutil.TimeStamp) bool {
	return now > timeutil.TimeStamp(setting.AppStartTime.Add(appRulesQuiet).Unix())
}

// appStopRule is the stop rule that ends a task's live app on its host now (docs/anorak/agents.md, "Stop rules"), ""
// when none does. The driver's and the agent's own stops, and the host's, come by their own roads.
func appStopRule(ctx context.Context, host *anorak_model.AgentRunner, app *anorak_model.AgentApp, now timeutil.TimeStamp) (agent.AppStopReason, error) {
	task, has, err := anorak_model.GetAgentTaskByID(ctx, app.TaskID)
	switch {
	case err != nil:
		return "", err
	case !has:
		return agent.AppStopAccessRevoked, nil
	case task.Archived:
		return agent.AppStopArchived, nil
	case task.Status == agent.StatusDone:
		return agent.AppStopCompleted, nil
	case task.DriverID != app.DriverID:
		return agent.AppStopTakeover, nil
	case !AgentsOn(ctx):
		return agent.AppStopSwitchedOff, nil
	case !host.Active():
		return agent.AppStopHostGone, nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, app.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return agent.AppStopAccessRevoked, nil
	} else if err != nil {
		return "", err
	}
	if ok, err := PreviewsAllowed(ctx, repo, host); err != nil {
		return "", err
	} else if !ok {
		return agent.AppStopSwitchedOff, nil
	}
	if ok, err := terminalAllowed(ctx, host, app.DriverID, app.RepoID); err != nil {
		return "", err
	} else if !ok {
		return agent.AppStopAccessRevoked, nil
	}
	if task.Status.IsActive() || !appRulesAwake(now) {
		return "", nil
	}
	ended, err := anorak_model.LastAgentTurnEnd(ctx, task.ID)
	if err != nil {
		return "", err
	}
	if last := max(app.StartedUnix, app.LookedUnix, timeutil.TimeStamp(ended)); last.AddDuration(setting.AnorakAgents.PreviewIdle) <= now {
		return agent.AppStopIdle, nil
	}
	return "", nil
}

// lockedAppStopRule is appStopRule with the task's row locked, so what the transaction writes next holds.
func lockedAppStopRule(ctx context.Context, host *anorak_model.AgentRunner, app *anorak_model.AgentApp, now timeutil.TimeStamp) (agent.AppStopReason, error) {
	if _, _, err := anorak_model.LockAgentTask(ctx, app.TaskID); err != nil {
		return "", err
	}
	return appStopRule(ctx, host, app, now)
}

// applyStopRules has a live run stop when a stop rule says so: an agent's app ends once its host stopped it, a
// terminal's run at once, as its process is the person's own. It answers the run as it is now.
func applyStopRules(ctx context.Context, host *anorak_model.AgentRunner, app *anorak_model.AgentApp, now timeutil.TimeStamp) (*anorak_model.AgentApp, error) {
	if app.StopReason == "" {
		reason, err := appStopRule(ctx, host, app, now)
		if err != nil || reason == "" {
			return app, err
		}
		marked := false
		if err := db.WithTx(ctx, func(ctx context.Context) error { // a turn, a takeover or a look since the rule was read counts
			if reason, err = lockedAppStopRule(ctx, host, app, now); err != nil || reason == "" {
				return err
			}
			marked, err = anorak_model.StopAgentAppFor(ctx, app, reason)
			return err
		}); err != nil || !marked {
			return app, err
		}
		app.State, app.StopReason = agent.AppStopping, reason
	}
	if app.Source != agent.AppSourceTerminal {
		return app, nil
	}
	return anorak_model.ApplyAppReport(ctx, app.ID, &agent.AppReport{State: agent.AppStopped}, now)
}

// endAppsWithoutHost ends the live runs whose agent host is gone, or was silent for as long as an app nobody looks at
// keeps running: nobody can have looked at them since. A host that comes back is told to stop them.
func endAppsWithoutHost(ctx context.Context) error {
	now := timeutil.TimeStampNow()
	ids, err := anorak_model.LiveAgentAppHosts(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		var ended []*anorak_model.AgentApp
		err := db.WithTx(ctx, func(ctx context.Context) error { // the host's report is read with the runs it would keep
			ended = nil
			host, has, err := anorak_model.LockAgentRunner(ctx, id)
			if err != nil || has && (!appRulesAwake(now) || host.LastOnlineUnix.AddDuration(setting.AnorakAgents.PreviewIdle) > now) {
				return err
			}
			apps, err := anorak_model.LiveAgentAppsOfHost(ctx, id)
			if err != nil {
				return err
			}
			for _, a := range apps {
				if _, err := anorak_model.ApplyAppReport(ctx, a.ID, &agent.AppReport{State: agent.AppStopped, Reason: agent.AppStopHostGone}, now); err != nil {
					return err
				}
				ended = append(ended, a)
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, a := range ended {
			noteAppEvents(ctx, a.RepoID, a.TaskID)
		}
	}
	return nil
}

// HostRunsApps reports whether the host may run apps, so it hears what to stop also while agents are off: a deleted
// task leaves no row that says it does.
func HostRunsApps(host *anorak_model.AgentRunner) bool {
	return slices.Contains(host.Capabilities.Extensions, agent.ExtensionPreviews)
}

// appStops answers a host's app reports (docs/anorak/agents.md, "What the agent host reports"). A report moves its
// run's row forward; a run the server doesn't have, or has for another host, person or task, is told to stop, and so is
// one the server decided to stop (the stop rules) and one whose row has ended, which confirms it to a host that reported it
// ended. A run its host says its agent stopped waits appAgentStopWait for the lease's report of it, which may come after
// this one. A terminal window's ports make or move its run (decision K). With every app listed (all), a run left out ends
// as endUnreported says. Rows are written before the answer, so a confirmation never comes before the end is
// recorded, and the events they owe their tasks' journals are written after.
func appStops(ctx context.Context, host *anorak_model.AgentRunner, apps []agent.AppReport, all bool) ([]agent.AppStop, error) {
	now := timeutil.TimeStampNow()
	var stops []agent.AppStop
	touched, reported := map[int64]int64{}, map[string]bool{}
	defer func() {
		for taskID, repoID := range touched {
			noteAppEvents(ctx, repoID, taskID)
		}
	}()
	if !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPreviews) { // it restarted to stop listing them, which ended its apps
		live, err := anorak_model.LiveAgentAppsOfHost(ctx, host.ID)
		if err != nil {
			return nil, err
		}
		for _, a := range live {
			if _, err := anorak_model.ApplyAppReport(ctx, a.ID, &agent.AppReport{State: agent.AppStopped, Reason: agent.AppStopSwitchedOff}, now); err != nil {
				return nil, err
			}
			touched[a.TaskID] = a.RepoID
		}
		return nil, nil
	}
	for i := range apps {
		rep := &apps[i]
		reported[rep.Run+rep.Window] = true
		if rep.Source == agent.AppSourceTerminal {
			if err := terminalApp(ctx, host, rep, now, touched); err != nil {
				return nil, err
			}
			continue
		}
		row, err := anorak_model.GetAgentApp(ctx, rep.Run)
		if err != nil {
			return nil, err
		}
		if row == nil || row.Source != agent.AppSourceAgent || row.HostID != host.ID || row.DriverID != rep.Person || row.RepoID != rep.Repo || row.TaskIndex != rep.Task {
			stops = append(stops, agent.AppStop{Run: rep.Run, Reason: agent.AppStopAccessRevoked})
			continue
		}
		if rep.State == agent.AppStopped && rep.Reason == agent.AppStopAgent {
			if waits, err := anorak_model.AwaitAgentAppStop(ctx, row, now, appAgentStopWait); err != nil {
				return nil, err
			} else if waits {
				continue // unconfirmed, so its host reports it again
			}
		}
		if row, err = anorak_model.ApplyAppReport(ctx, row.ID, appReportOf(rep, false), now); err != nil {
			return nil, err
		}
		if row != nil && row.Live() {
			if row, err = applyStopRules(ctx, host, row, now); err != nil {
				return nil, err
			}
		}
		if row == nil { // deleted meanwhile
			stops = append(stops, agent.AppStop{Run: rep.Run, Reason: agent.AppStopAccessRevoked})
			continue
		}
		touched[row.TaskID] = row.RepoID
		switch {
		case row.State.Ended():
			// the host takes a stop naming a run it reported ended as the confirmation, whatever its reason
			stops = append(stops, agent.AppStop{Run: row.ID, Reason: cmp.Or(row.StopReason, agent.AppStopHostStopped)})
		case row.StopReason != "": // the server's decision, until the host reports the run ended
			stops = append(stops, agent.AppStop{Run: row.ID, Reason: row.StopReason})
		}
	}
	if all {
		ended, err := endUnreported(ctx, host, reported, now)
		if err != nil {
			return nil, err
		}
		maps.Copy(touched, ended)
		listening, err := anorak_model.ListeningStoppedApps(ctx, host.ID)
		if err != nil {
			return nil, err
		}
		for _, a := range listening {
			if !reported[a.Window] {
				if err := anorak_model.SetStoppedAppPorts(ctx, a, nil); err != nil {
					return nil, err
				}
			}
		}
	}
	return stops[:min(len(stops), agent.MaxAppReports)], nil
}

// ReservedPorts are the server's own ports, which a host never reports as an app's: HTTP, SSH and every preview port.
// PREVIEW_PORTS is bounded so they all fit.
func ReservedPorts() []int {
	var ports []int
	if p, err := strconv.Atoi(setting.HTTPPort); err == nil && p > 0 {
		ports = append(ports, p)
	}
	if !setting.SSH.Disabled {
		for _, p := range []int{setting.SSH.Port, setting.SSH.ListenPort} {
			if p > 0 {
				ports = append(ports, p)
			}
		}
	}
	for p := setting.AnorakAgents.PreviewPortFirst; p <= setting.AnorakAgents.PreviewPortLast; p++ {
		ports = append(ports, p)
	}
	slices.Sort(ports)
	return slices.Compact(ports)
}
