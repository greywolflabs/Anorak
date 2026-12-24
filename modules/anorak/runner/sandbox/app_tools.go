// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"errors"
	"os/user"
	"slices"
	"strconv"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

// The agent's app tools on the host (docs/anorak/agents.md, "The tools"): the lease's task's app, in its folder.

// appWaitEvery is how often a wait for an app looks at it again.
var appWaitEvery = 250 * time.Millisecond

// StartTaskApp starts the lease's task's app under the run the server made, and returns once its program started.
func (u *UnixUser) StartTaskApp(ctx context.Context, lease *agent.Lease, run string, req agent.AppStartRequest) error {
	k, err := u.leaseKey(lease)
	if err != nil {
		return err
	}
	return u.StartApp(ctx, AppStart{Person: k.Person, Repo: k.Repo, Kind: k.Kind, Task: lease.Task, Run: run, Command: req.Command, Dir: cmpDir(req.Dir), Port: req.Port})
}

// withoutPorts are ports but the reserved ones, at most agent.MaxAppPorts.
func withoutPorts(ports, reserved []int) []int {
	out := make([]int, 0, len(ports))
	for _, p := range ports {
		if !slices.Contains(reserved, p) && len(out) < agent.MaxAppPorts {
			out = append(out, p)
		}
	}
	return out
}

func cmpDir(dir string) string {
	if dir == "" {
		return "."
	}
	return dir
}

// TaskApp is the lease's task's current app run on this host, or its latest one, nil when it has none.
func (u *UnixUser) TaskApp(_ context.Context, lease *agent.Lease) (*runner.AppView, error) {
	k, err := u.leaseKey(lease)
	if err != nil {
		return nil, err
	}
	rec, has, err := u.records.load(k)
	if err != nil || !has {
		return nil, err
	}
	for _, a := range rec.appRuns() {
		if a.Task == lease.Task {
			return u.appView(k, a), nil
		}
	}
	return nil, nil //nolint:nilnil // no run is no error, its readers check for nil
}

// appView is a run as the tools show it: the launcher's live state and ports while it runs.
func (u *UnixUser) appView(k Key, a *AppRun) *runner.AppView {
	v := &runner.AppView{Run: a.Run, State: a.State, Status: a.Status, Reason: a.Reason, Ended: a.Ended, Exec: a.Exec}
	if p := u.proc(k, a.Run); p != nil && appActive(a) {
		p.mu.Lock()
		v.State, v.Ports = p.state, p.ports
		p.mu.Unlock()
		u.apps.mu.Lock()
		reserved := u.apps.reserved
		u.apps.mu.Unlock()
		v.Ports = withoutPorts(v.Ports, reserved)
	}
	return v
}

// WaitTaskApp waits until the run listens (on its expected port, when it named one), or ends, or ctx ends, and
// answers it as it is then.
func (u *UnixUser) WaitTaskApp(ctx context.Context, lease *agent.Lease, run string) (*runner.AppView, error) {
	for tick := time.NewTicker(appWaitEvery); ; {
		v, err := u.TaskApp(ctx, lease)
		if err != nil || v == nil || v.Run != run {
			tick.Stop()
			return v, err
		}
		if v.State != agent.AppStarting {
			tick.Stop()
			return v, nil
		}
		select {
		case <-ctx.Done():
			tick.Stop()
			return v, nil
		case <-tick.C:
		}
	}
}

// StopTaskApp stops the lease's task's run for reason, and waits until it ended.
func (u *UnixUser) StopTaskApp(ctx context.Context, lease *agent.Lease, run string, reason agent.AppStopReason) (*runner.AppView, error) {
	k, err := u.leaseKey(lease)
	if err != nil {
		return nil, err
	}
	v, err := u.TaskApp(ctx, lease)
	if err != nil || v == nil || v.Run != run {
		return v, err
	}
	if err := u.stopApp(ctx, k, run, reason); err != nil {
		return nil, err
	}
	return u.TaskApp(ctx, lease)
}

// TaskAppOutput is the last of the run's output, as its file holds it, read as the account its record names.
func (u *UnixUser) TaskAppOutput(ctx context.Context, lease *agent.Lease, v *runner.AppView) ([]byte, error) {
	k, err := u.leaseKey(lease)
	if err != nil {
		return nil, err
	}
	return u.keptAppOutput(ctx, k, v.Exec)
}

// AppOutput is the last of an agent's app run's output, wherever the run's record is.
func (u *UnixUser) AppOutput(ctx context.Context, run string) ([]byte, error) {
	if u.records == nil {
		return nil, runner.ErrAppNotFound
	}
	all, err := u.records.list()
	if err != nil {
		return nil, err
	}
	for _, rec := range all {
		if a := rec.appRun(run); a != nil {
			return u.keptAppOutput(ctx, rec.Key, a.Exec)
		}
	}
	return nil, runner.ErrAppNotFound
}

func (u *UnixUser) keptAppOutput(ctx context.Context, k Key, exec string) ([]byte, error) {
	if account, err := user.Lookup(k.OSUser); err != nil || account.Uid != strconv.Itoa(k.UID) {
		return nil, errors.New("the app's account is gone")
	}
	return run(u.historical(ctx, k.OSUser, k.UID, "app-output", "--exec", exec), nil)
}
