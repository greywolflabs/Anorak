// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/cron"

	"github.com/google/uuid"
)

// A task's app, started by its agent (docs/anorak/agents.md, "The tools"): start_app's lease route makes the run's row
// before the host starts anything, the host reports the run on its lease and in its heartbeat, and the server writes
// what the task's journal says of it from the transitions its row's changes left.

// appStartGrace is how long a run may go unreported in a heartbeat that lists every app before the server takes it as
// never started on the host (or gone with its record), once the attempt that started it ended.
var appStartGrace = timeutil.TimeStamp(120)

// appAgentStopWait is how long a heartbeat's report of a run its agent stopped waits for stop_app's own report on the
// lease route, the only one that may give that reason, before it ends the run as the host's stop.
const appAgentStopWait = timeutil.TimeStamp(10)

// appsPersonLockKey is the lock every new app of a person's takes, so their cap holds.
func appsPersonLockKey(id int64) string { return "anorak_apps_person_" + strconv.FormatInt(id, 10) }

// leaseAppDriver is the attempt's turn's driver, as leaseTurnDriver, in a build turn of a person's task that may run
// apps on this host with every switch on, read afresh. Its refusals tell the agent why.
func leaseAppDriver(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*leaseDriver, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	switch {
	case d.task.NodeRunID != 0:
		return nil, agentErr(http.StatusForbidden, "refused", "a pipeline's agent node doesn't start apps")
	case d.turn.Mode != agent.PhaseBuild:
		return nil, agentErr(http.StatusForbidden, "refused", "apps start only in build turns")
	case !slices.Contains(runner.Capabilities.Extensions, agent.ExtensionPreviews):
		return nil, agentErr(http.StatusForbidden, "refused", "this agent host doesn't run apps: ask its admin")
	case d.turn.Identity.CredentialOwnerID != d.task.DriverID: // the host keeps an app under the account it runs as
		return nil, agentErr(http.StatusForbidden, "refused", "apps start only in turns run on the driver's own account")
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return nil, err
	}
	if !instance.PreviewsOn() {
		return nil, agentErr(http.StatusForbidden, "refused", "Preview is switched off on this server")
	}
	s, err := anorak_model.GetAgentRepoSetting(ctx, d.repo.ID)
	if err != nil {
		return nil, err
	}
	if s.PreviewsOff {
		return nil, agentErr(http.StatusForbidden, "refused", "Preview is switched off for this repository")
	}
	if ok, err := CanRunAgents(ctx, d.driver, d.perm, d.repo); err != nil || !ok {
		return nil, cmp.Or[error](err, agentErr(http.StatusForbidden, "refused", "the task's driver can no longer run this repository's agents"))
	}
	return d, nil
}

// appFolderKind is the folder a task's app runs in: its own build folder, or the project folder its tasks share.
func appFolderKind(task *anorak_model.AgentTask) agent.WorkspaceKind {
	if task.WorkspaceMode == agent.WorkspaceProject {
		return agent.WorkspaceProjectFolder
	}
	return agent.WorkspaceBuild
}

// AgentLeaseStartApp makes the run of start_app's call: the task's app running already answers it, and a project folder
// another task's app holds, or the driver's apps at the cap, refuse. The row is made under the repo's agent lock, which
// a takeover's write holds too, and the driver's own lock, which every start of theirs takes, with the lease, the
// driver and the group checked again under them.
func AgentLeaseStartApp(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, req agent.AppStartRequest) (*agent.AppStartAnswer, error) {
	if msg := req.Check(); msg != "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s", msg)
	}
	d, err := leaseAppDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	release, err := globallock.Lock(ctx, anorak_model.AgentRepoLockKey(d.repo.ID))
	if err != nil {
		return nil, err
	}
	defer release()
	releasePerson, err := globallock.Lock(ctx, appsPersonLockKey(d.driver.ID))
	if err != nil {
		return nil, err
	}
	defer releasePerson()
	if d, err = leaseAppDriver(ctx, runner, attemptID, gen); err != nil { // a takeover may have come first
		return nil, err
	}
	if err := checkLeaseTool(ctx, d, attemptID, agent.ToolStartApp); err != nil {
		return nil, err
	}
	live, err := anorak_model.LiveAgentAppsOfDriver(ctx, d.driver.ID)
	if err != nil {
		return nil, err
	}
	kind := appFolderKind(d.task)
	for _, a := range live {
		switch {
		case a.TaskID == d.task.ID:
			return &agent.AppStartAnswer{Run: a.ID, State: a.State, Ports: a.Ports, Running: true}, nil
		case kind == agent.WorkspaceProjectFolder && a.RepoID == d.repo.ID && a.Kind == agent.WorkspaceProjectFolder && a.Source == agent.AppSourceAgent:
			return nil, agentErr(http.StatusConflict, "busy", "task #%d's app runs in this project folder: stop it there first (stop_app in that task, or from its Preview)", a.TaskIndex)
		}
	}
	if len(live) >= agent.MaxAppsPerPerson {
		return nil, agentErr(http.StatusConflict, "busy", "%s runs %d apps already, the most a person may: %s. Stop one with stop_app in its task, or from its task's Preview, then start this one",
			d.driver.Name, len(live), appsList(ctx, live))
	}
	path := ""
	if req.Path != "" {
		if path, err = redactAppPath(ctx, d.task, req.Path); err != nil {
			return nil, err
		}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	a := &anorak_model.AgentApp{
		ID: id.String(), OwnerID: d.repo.OwnerID, RepoID: d.repo.ID, TaskID: d.task.ID, TaskIndex: d.task.Index, DriverID: d.driver.ID,
		HostID: runner.ID, Kind: kind, Source: agent.AppSourceAgent, Attempt: attemptID, Path: path, State: agent.AppStarting,
		StartedUnix: timeutil.TimeStampNow(),
	}
	if err := anorak_model.InsertAgentApp(ctx, a); err != nil {
		return nil, err
	}
	return &agent.AppStartAnswer{Run: a.ID, State: a.State}, nil
}

// appsList names a person's running apps by their repos and tasks, for the agent.
func appsList(ctx context.Context, apps []*anorak_model.AgentApp) string {
	names := make([]string, 0, len(apps))
	for _, a := range apps {
		name := fmt.Sprintf("task #%d", a.TaskIndex)
		if repo, err := repo_model.GetRepositoryByID(ctx, a.RepoID); err == nil {
			name = repo.FullName() + name[len("task "):]
		}
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

// redactAppPath is a page path as the journal keeps it: redacted with the task's rules, and "/" when redaction left it
// no path of the app's own.
func redactAppPath(ctx context.Context, task *anorak_model.AgentTask, path string) (string, error) {
	san, err := newTaskSanitizer(ctx, task)
	if err != nil {
		return "", err
	}
	b, _, err := san.SanitizeData([]byte(strconv.Quote(path)), true)
	if err != nil {
		return "", err
	}
	if s, err := strconv.Unquote(string(b)); err == nil && agent.ValidAppPath(s) {
		return s, nil
	}
	return "/", nil
}

// hostStopReasons are the reasons a host gives a stop of its own; any other is the server's, which a report only
// carries back.
var hostStopReasons = []agent.AppStopReason{agent.AppStopFolderMoved, agent.AppStopFolderRemoved, agent.AppStopHostStopped}

// appReportOf is a host's report as the server takes it: a reason the host may give (agent's only on the lease route),
// a status that is an exit status or a signal, never free text.
func appReportOf(rep *agent.AppReport, lease bool) *agent.AppReport {
	r := *rep
	if !slices.Contains(hostStopReasons, r.Reason) && (!lease || r.Reason != agent.AppStopAgent) {
		r.Reason = ""
	}
	if !agent.ValidAppStatus(r.Status) {
		r.Status = ""
	}
	return &r
}

// AgentLeaseReportApp takes the host's word on a run of the lease's task, which it started for this lease: how it
// stands, its ports, and how it ended. Its answer says when the server wants the run stopped.
func AgentLeaseReportApp(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64, run string, rep agent.AppReport) (*agent.AppReportAnswer, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	row, err := anorak_model.GetAgentApp(ctx, run)
	if err != nil {
		return nil, err
	}
	if row == nil || row.TaskID != d.task.ID || row.HostID != runner.ID || row.Source != agent.AppSourceAgent {
		return nil, agentErr(http.StatusNotFound, "not_found", "no such app of this task")
	}
	rep.Run, rep.Person, rep.Repo, rep.Kind, rep.Task, rep.Source, rep.Window = row.ID, row.DriverID, d.repo.ID, row.Kind, row.TaskIndex, agent.AppSourceAgent, ""
	if err := rep.Valid(); err != nil {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "%s", err.Error())
	}
	if row, err = anorak_model.ApplyAppReport(ctx, row.ID, appReportOf(&rep, true), timeutil.TimeStampNow()); err != nil {
		return nil, err
	}
	if row == nil { // its task was deleted meanwhile
		return nil, agentErr(http.StatusNotFound, "not_found", "no such app of this task")
	}
	noteAppEvents(ctx, d.repo.ID, d.task.ID)
	answer := &agent.AppReportAnswer{State: row.State}
	if row.Live() && row.StopReason != "" {
		answer.Stop = row.StopReason
	}
	return answer, nil
}

// AgentLeaseAppStatus answers the lease's task's app run: the current one, or the latest that ended.
func AgentLeaseAppStatus(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*agent.AppStatusAnswer, error) {
	d, err := leaseTurnDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	a, err := anorak_model.LiveAgentAppOfTask(ctx, d.task.ID)
	if err == nil && a == nil {
		a, err = anorak_model.LatestAgentAppOfTask(ctx, d.task.ID)
	}
	if err != nil || a == nil {
		return &agent.AppStatusAnswer{}, err
	}
	ports := a.Ports
	if !a.Live() {
		ports = nil
	}
	return &agent.AppStatusAnswer{Run: a.ID, State: a.State, Ports: ports, Source: a.Source, Started: int64(a.StartedUnix), Looked: int64(a.LookedUnix), Reason: a.StopReason, Status: a.Status}, nil
}

// startAppCard is start_app's card: the command, the folder, the driver and the host, and that it keeps running.
func startAppCard(ctx context.Context, c *cardCall, input json.Value, _ *agent.CardContent) (string, agent.LeaseRequest, error) {
	var in agent.AppStartRequest
	if json.Unmarshal(input, &in) != nil {
		return "", agent.LeaseRequest{}, cardInvalid("give the app's command as a list: the program and its arguments")
	}
	req := agent.AppStartRequest{Command: in.Command, Dir: in.Dir, Port: in.Port, Path: in.Path}
	if req.Dir == "." {
		req.Dir = ""
	}
	if msg := req.Check(); msg != "" {
		return "", agent.LeaseRequest{}, cardInvalid("%s", msg)
	}
	if _, err := leaseAppDriver(ctx, c.runner, c.attemptID, c.gen); err != nil {
		return "", agent.LeaseRequest{}, err
	}
	folder := "task/" + strconv.FormatInt(c.d.task.Index, 10)
	if c.d.task.Branch != "" {
		folder = c.d.task.Branch
	}
	if appFolderKind(c.d.task) == agent.WorkspaceProjectFolder {
		folder = "the project folder"
	}
	if req.Dir != "" {
		folder += "/" + req.Dir
	}
	words := fmt.Sprintf("Start the app: `%s`, in %s, as %s, on %s", shellWords(req.Command), folder, c.d.driver.Name, c.runner.Name)
	if req.Port > 0 {
		words += fmt.Sprintf(", on port %d", req.Port)
	}
	words += "; it keeps running after this turn until it's stopped"
	body, err := json.Marshal(req)
	return words, agent.LeaseRequest{Method: http.MethodPost, Path: "/apps", Body: body}, err
}

// shellWords is a command as a shell would take it, each word quoted when it needs to be.
func shellWords(command []string) string {
	words := make([]string, len(command))
	for i, w := range command {
		if w != "" && !strings.ContainsFunc(w, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=@%+,", r))
		}) {
			words[i] = w
			continue
		}
		words[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(words, " ")
}

// startAppGranted reports whether the driver's Always for this task covers a start with pin.
func startAppGranted(ctx context.Context, d *leaseDriver, pin string) (bool, error) {
	if d.task.Permissions.Resolve(false)[agent.GroupCommands] != agent.PermissionAsk {
		return false, nil
	}
	return anorak_model.HasAgentAppGrant(ctx, d.task.ID, d.driver.ID, pin)
}

// noteAppEvents writes the events the task's runs owe its journal, logging a failure: the sweep writes them later.
func noteAppEvents(ctx context.Context, repoID, taskID int64) {
	if err := writeAppEvents(ctx, repoID, taskID); err != nil {
		log.Error("%s agents note the apps of task %d of repo %d: %v", logPrefix, taskID, repoID, err)
	}
}

// writeAppEvents writes the task's runs' transitions to its journal, oldest first, under IDs derived from the repo, the
// run and its transition number, so a transition another pass wrote already is never written twice; then drops them.
// A damaged task takes nothing, so its transitions go.
func writeAppEvents(ctx context.Context, repoID, taskID int64) error {
	task, has, err := anorak_model.GetAgentTaskByID(ctx, taskID)
	if err != nil {
		return err
	}
	if !has { // a deleted task has no journal to tell
		return anorak_model.DeleteAgentAppTransitionsOfTask(ctx, taskID)
	}
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if err != nil {
		return err
	}
	for range maxAppendTries {
		ts, err := anorak_model.AgentAppTransitionsOfTask(ctx, taskID, journal.MaxBatchEvents)
		if err != nil || len(ts) == 0 {
			return err
		}
		ids := make([]int64, len(ts))
		for i, t := range ts {
			ids[i] = t.ID
		}
		_, err = appendAgentTask(ctx, repo, task.Index, func(t *anorak_model.AgentTask) (*writePlan, error) {
			if t == nil || t.ID != taskID {
				return &writePlan{done: true}, nil
			}
			var events []agent.Envelope
			for _, tr := range ts {
				id := derivedEventID(fmt.Appendf(nil, "x.preview\x00%d\x00%s\x00%d", repoID, tr.Run, tr.N))
				if _, held, err := anorak_model.GetAgentEventByKey(ctx, t.ID, id); err != nil {
					return nil, err
				} else if held {
					continue
				}
				events = append(events, agent.Envelope{ID: id, Kind: tr.Kind, Actor: agent.Actor{Type: agent.ActorSystem}, Data: json.Value(tr.Data)})
			}
			if len(events) == 0 {
				return &writePlan{done: true}, nil
			}
			return &writePlan{events: events}, nil
		})
		if err != nil && !errors.Is(err, errAgentsDamaged) {
			return err
		}
		if err := anorak_model.DeleteAgentAppTransitions(ctx, ids); err != nil {
			return err
		}
	}
	return nil
}

// SweepAppEvents writes the events runs still owe their tasks' journals: a server stopped between a run's change and
// its journal's write.
func SweepAppEvents(ctx context.Context) error {
	tasks, err := anorak_model.TasksOwedAgentAppEvents(ctx, 1000)
	if err != nil {
		return err
	}
	for taskID, repoID := range tasks {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		noteAppEvents(ctx, repoID, taskID)
	}
	return nil
}

// endUnreported ends a host's live runs that a heartbeat listing every app left out: an agent's run whose attempt ended
// and that started over appStartGrace ago never reached the host's record, or went with it, and a terminal window's run
// listens no more. A run still listed keeps its row until the host reports its end.
func endUnreported(ctx context.Context, host *anorak_model.AgentRunner, reported map[string]bool, now timeutil.TimeStamp) (map[int64]int64, error) {
	var live []*anorak_model.AgentApp
	if err := db.GetEngine(ctx).Where("host_id = ?", host.ID).In("state", agent.AppStarting, agent.AppRunning, agent.AppStopping).Find(&live); err != nil {
		return nil, err
	}
	touched := map[int64]int64{}
	for _, a := range live {
		var rep *agent.AppReport
		switch {
		case a.Source == agent.AppSourceTerminal && !reported[a.Window]:
			var err error
			if rep, err = goneWindowReport(ctx, a); err != nil {
				return nil, err
			}
		case a.Source == agent.AppSourceAgent && !reported[a.ID] && a.StartedUnix+appStartGrace < now:
			lease, has, err := anorak_model.GetAgentLease(ctx, a.TaskID)
			if err != nil {
				return nil, err
			}
			if has && lease.AttemptID == a.Attempt && lease.State != anorak_model.LeaseEnded {
				continue // its start may still be on its way to the host
			}
			rep = &agent.AppReport{State: agent.AppCrashed, Status: "not started"}
			if a.Ran {
				rep = &agent.AppReport{State: agent.AppStopped, Reason: agent.AppStopHostStopped}
			}
		default:
			continue
		}
		if _, err := anorak_model.ApplyAppReport(ctx, a.ID, rep, now); err != nil {
			return nil, err
		}
		touched[a.TaskID] = a.RepoID
	}
	return touched, nil
}

var (
	// ErrNoStoppedApp is a task without a terminal app to open again.
	ErrNoStoppedApp = errors.New("no app of the task's terminal to open again")
	// ErrTooManyApps is a person who runs as many apps as one may.
	ErrTooManyApps = errors.New("the person runs as many apps as one may")
)

// ReopenTerminalApp gives the driver's terminal window a new run after a stop rule ended its last (decision K), on the
// ports the window was last seen listening on: its host proves every connection, and its next heartbeat corrects them.
func ReopenTerminalApp(ctx context.Context, taskID, driverID int64) error {
	release, err := globallock.Lock(ctx, appsPersonLockKey(driverID))
	if err != nil {
		return err
	}
	a, err := reopenTerminalApp(ctx, taskID, driverID)
	release() // before the journal's write, which takes the repo's lock: a start takes that one first
	if err != nil {
		return err
	}
	noteAppEvents(ctx, a.RepoID, a.TaskID)
	return nil
}

func reopenTerminalApp(ctx context.Context, taskID, driverID int64) (*anorak_model.AgentApp, error) {
	live, err := anorak_model.LiveAgentAppsOfDriver(ctx, driverID)
	if err != nil {
		return nil, err
	}
	old, err := anorak_model.StoppedTerminalApp(ctx, taskID, driverID)
	if err != nil {
		return nil, err
	}
	if old == nil || slices.ContainsFunc(live, func(a *anorak_model.AgentApp) bool { return a.TaskID == taskID }) {
		return nil, ErrNoStoppedApp
	}
	if len(live) >= agent.MaxAppsPerPerson {
		return nil, ErrTooManyApps
	}
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, old.HostID)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, ErrNoStoppedApp
	}
	opening := old.Opening
	if old.Kind == agent.WorkspaceProjectFolder {
		runs, err := anorak_model.TerminalAppsOfFolder(ctx, old.HostID, old.RepoID, old.DriverID)
		if err != nil {
			return nil, err
		}
		if latest := windowRun(runs, old.Window); latest == nil || latest.ID != old.ID {
			return nil, ErrNoStoppedApp // another task's since
		}
		if o, err := anorak_model.GetAgentFolderOpening(ctx, old.DriverID, old.RepoID, old.HostID); err != nil {
			return nil, err
		} else if o != nil {
			opening = o.Opening // choosing this task is later than any opening
		}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	now := timeutil.TimeStampNow()
	a := &anorak_model.AgentApp{
		ID: id.String(), OwnerID: old.OwnerID, RepoID: old.RepoID, TaskID: old.TaskID, TaskIndex: old.TaskIndex, DriverID: old.DriverID, HostID: old.HostID,
		Kind: old.Kind, Source: old.Source, Window: old.Window, Path: old.Path, State: agent.AppRunning, Ports: old.Ports, StartedUnix: now, LookedUnix: now, Opening: opening,
	}
	return a, db.WithTx(ctx, func(ctx context.Context) error {
		if reason, err := lockedAppStopRule(ctx, host, a, now); err != nil {
			return err
		} else if reason != "" {
			return ErrNoStoppedApp
		}
		if err := anorak_model.SetStoppedAppPorts(ctx, old, nil); err != nil {
			return err
		}
		return anorak_model.InsertAgentApp(ctx, a)
	})
}

// leaseAppTools says whether a turn's lease offers the app tools: a build turn of a person's task on a host listing
// ext:previews, with every switch on.
func leaseAppTools(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn, runnerID int64) (bool, error) {
	if turn.Mode != agent.PhaseBuild || task.NodeRunID != 0 || turn.Identity.CredentialOwnerID != task.DriverID {
		return false, nil
	}
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, runnerID)
	if err != nil || !has {
		return false, err
	}
	return PreviewsAllowed(ctx, repo, host)
}

var registerSweepAppEventsTask = func() error {
	return cron.RegisterTask("anorak_app_events_sweep", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 5m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return SweepAppEvents(ctx)
		})
}
