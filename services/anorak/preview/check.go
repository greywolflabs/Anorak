// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
)

// SwitchedOn reports whether previews are on for the instance and the repo: off, every preview route is not found.
func SwitchedOn(ctx context.Context, repoID int64) (bool, error) {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil || !instance.PreviewsOn() {
		return false, err
	}
	rs, err := anorak_model.GetAgentRepoSetting(ctx, repoID)
	if err != nil {
		return false, err
	}
	return !rs.PreviewsOff, nil
}

// driverMay reports whether the person may open the task's previews: its driver, on a person's task, allowed to run
// the repo's agents.
func driverMay(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) (bool, error) {
	if doer == nil || task.DriverID != doer.ID || task.NodeRunID != 0 || task.RepoID != repo.ID || !doer.IsActive || doer.ProhibitLogin {
		return false, nil
	}
	return anorak_service.CanRunAgents(ctx, doer, perm, repo)
}

// hostServes reports whether the host may carry the person's previews of the repo now: the one the person's tasks
// there run on, listing previews, online and mapping them.
func hostServes(ctx context.Context, repo *repo_model.Repository, personID, hostID int64) (*anorak_model.AgentRunner, bool, error) {
	host, err := anorak_service.RepoAgentHostFor(ctx, repo, personID)
	if err != nil || host == nil || hostID != 0 && host.ID != hostID {
		return nil, false, err
	}
	if !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPreviews) || !anorak_service.AgentHostOnline(host) {
		return nil, false, nil
	}
	maps, err := anorak_service.AgentHostMaps(ctx, host, personID)
	return host, maps, err
}

// hostReachable reports whether the host holds the control socket previews are asked over, on whichever server process:
// a host that stopped still counts as online for a while. Open previews don't end by it, as a host connects again
// within moments.
func hostReachable(ctx context.Context, hostID int64) (bool, error) {
	c, has, err := anorak_model.GetAgentTerminalControl(ctx, hostID)
	return has && c.Live(timeutil.TimeStampNow()), err
}

// passHolds checks a redeemed or unredeemed pass afresh: the run still serves its port, the person is still the
// task's driver and may run its agents, the session that asked is still signed in, every switch is on, and the host
// still carries it. Anything it can't read fails it.
func passHolds(ctx context.Context, p *anorak_model.AgentPreviewPass) bool {
	ok, err := passHoldsErr(ctx, p)
	if err != nil {
		log.Warn("preview: checking a pass of run %s port %d failed: %v", p.AppID, p.AppPort, err)
	}
	return ok && err == nil
}

func passHoldsErr(ctx context.Context, p *anorak_model.AgentPreviewPass) (bool, error) {
	app, err := anorak_model.GetAgentApp(ctx, p.AppID)
	if err != nil || app == nil || !app.Serves(p.AppPort) || app.DriverID != p.UserID {
		return false, err
	}
	if on, err := SwitchedOn(ctx, app.RepoID); err != nil || !on {
		return false, err
	}
	task, has, err := anorak_model.GetAgentTaskByID(ctx, app.TaskID)
	if err != nil || !has {
		return false, err
	}
	if exists, err := SessionExists(p.SessionID); err != nil || !exists {
		return false, err
	}
	doer, err := user_model.GetUserByID(ctx, p.UserID)
	if err != nil {
		return false, err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, app.RepoID)
	if err != nil {
		return false, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return false, err
	}
	if may, err := driverMay(ctx, doer, perm, repo, task); err != nil || !may {
		return false, err
	}
	host, serves, err := hostServes(ctx, repo, doer.ID, app.HostID)
	if err != nil || !serves {
		return false, err
	}
	return anorak_service.PreviewsAllowed(ctx, repo, host)
}

// checked caches a cookie's checks for CheckCache, per process.
type checkedPass struct {
	pass  *anorak_model.AgentPreviewPass
	until time.Time
}

var checked = struct {
	sync.Mutex
	m     map[string]checkedPass // by pass
	ended uint64                 // passes ended so far: a check begun before one doesn't cache its success
}{m: map[string]checkedPass{}}

// sweepChecked forgets the checks past CheckCache.
func sweepChecked() {
	checked.Lock()
	defer checked.Unlock()
	now := time.Now()
	maps.DeleteFunc(checked.m, func(_ string, c checkedPass) bool { return !now.Before(c.until) })
}

// cookiePass returns the pass a preview cookie stands for at the address, checked within CheckCache, or a code.
func cookiePass(ctx context.Context, value string, a *address) (*anorak_model.AgentPreviewPass, string) {
	id, secret, ok := splitPass(value)
	if !ok {
		return nil, CodeNotAllowed
	}
	checked.Lock()
	c, hit := checked.m[id]
	ended := checked.ended
	checked.Unlock()
	if hit && time.Now().Before(c.until) {
		if !anorak_model.PreviewSecretMatches(secret, c.pass.CookieHash) || c.pass.AppID != a.appID || c.pass.AppPort != a.appPort {
			return nil, CodeNotAllowed
		}
		return c.pass, ""
	}
	p, err := anorak_model.GetAgentPreviewPass(ctx, id)
	switch {
	case err != nil:
		log.Warn("preview: reading a pass failed: %v", err)
		return nil, CodeEnded
	case p == nil:
		return nil, CodeEnded // gone with its run or a failed check
	case p.RedeemedUnix == 0 || !anorak_model.PreviewSecretMatches(secret, p.CookieHash) || p.AppID != a.appID || p.AppPort != a.appPort:
		return nil, CodeNotAllowed
	}
	if !a.claimHolds(ctx) || !passHolds(ctx, p) {
		endPass(ctx, p.ID)
		return nil, CodeEnded
	}
	checked.Lock()
	if checked.ended == ended {
		checked.m[id] = checkedPass{pass: p, until: time.Now().Add(CheckCache)}
	}
	checked.Unlock()
	return p, ""
}

// endPass ends a pass's cookie and the connections it carries.
func endPass(ctx context.Context, id string) {
	forget := func() {
		checked.Lock()
		delete(checked.m, id)
		checked.ended++
		checked.Unlock()
	}
	forget()
	if err := anorak_model.DeleteAgentPreviewPass(ctx, id); err != nil {
		log.Warn("preview: deleting a pass failed: %v", err)
	}
	forget() // also a check that read the row while it was being deleted
	open.cancel(func(c *openConn) bool { return c.pass == id })
}

// openConn is a request being served, which a failed check cancels.
type openConn struct {
	pass   string
	addr   string // the address's key
	cancel context.CancelFunc
}

type openConns struct {
	sync.Mutex
	m map[*openConn]struct{}
}

var open = &openConns{m: map[*openConn]struct{}{}}

func (o *openConns) add(c *openConn) func() {
	o.Lock()
	o.m[c] = struct{}{}
	o.Unlock()
	return func() {
		o.Lock()
		delete(o.m, c)
		o.Unlock()
	}
}

func (o *openConns) cancel(match func(*openConn) bool) {
	o.Lock()
	defer o.Unlock()
	for c := range o.m {
		if match(c) {
			c.cancel()
			delete(o.m, c)
		}
	}
}

// passes are the passes of the requests being served.
func (o *openConns) passes() []string {
	o.Lock()
	defer o.Unlock()
	var ids []string
	for c := range o.m {
		if !slices.Contains(ids, c.pass) {
			ids = append(ids, c.pass)
		}
	}
	return ids
}

// recheckOpen checks every pass with a request still served, uncached, and ends those that fail.
func recheckOpen(ctx context.Context) {
	for _, id := range open.passes() {
		p, err := anorak_model.GetAgentPreviewPass(ctx, id)
		if err == nil && p != nil && passHolds(ctx, p) {
			continue
		}
		endPass(ctx, id)
	}
}

// looked notes the last use of each run, so the app row is written at most once a minute per process.
var looked = struct {
	sync.Mutex
	m map[string]time.Time
}{m: map[string]time.Time{}}

func noteLooked(ctx context.Context, appID string) {
	now := time.Now()
	looked.Lock()
	last := looked.m[appID]
	due := now.Sub(last) >= time.Minute
	if due {
		looked.m[appID] = now
	}
	looked.Unlock()
	if due {
		if err := anorak_model.NoteAgentAppLooked(ctx, appID, timeutil.TimeStamp(now.Unix())); err != nil {
			log.Warn("preview: noting run %s looked at failed: %v", appID, err)
		}
	}
}

// forgetRun drops what this process keeps of a run that ended.
func forgetRun(appID string) {
	looked.Lock()
	delete(looked.m, appID)
	looked.Unlock()
	checked.Lock()
	maps.DeleteFunc(checked.m, func(_ string, c checkedPass) bool { return c.pass.AppID == appID })
	checked.ended++
	checked.Unlock()
}
