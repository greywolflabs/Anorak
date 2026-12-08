// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// HostConnections is a host that maps the person, as their Settings → Agents page shows it: the engines it runs and
// their sign-in to each, which belongs to them on that host and to nobody else on it.
type HostConnections struct {
	ID      int64              `json:"id"`
	Name    string             `json:"name"`
	Builtin bool               `json:"builtin"`
	Online  bool               `json:"online"`
	SignIn  bool               `json:"sign_in"` // it opens sign-in terminals
	Engines []EngineConnection `json:"engines"`
}

// EngineConnection is one engine of a host, with the person's sign-in to it there, if the host ever reported one.
type EngineConnection struct {
	Name       string           `json:"name"`
	Version    string           `json:"version"`
	Connection *ConnectionState `json:"connection"`
}

// ConnectionState is the metadata the host reported of a sign-in: never a credential.
type ConnectionState struct {
	Connected bool               `json:"connected"`
	Runnable  bool               `json:"runnable"` // connected with a login the host still runs
	Login     agent.Login        `json:"login"`
	Account   string             `json:"account"`
	Checked   timeutil.TimeStamp `json:"checked"`
}

// AgentConnections lists the hosts the doer may sign in on, the built-in one first, with their sign-ins on each.
func AgentConnections(ctx context.Context, doer *user_model.User) ([]*HostConnections, error) {
	hosts, err := signInHosts(ctx, doer)
	if err != nil {
		return nil, err
	}
	hostIDs := make([]int64, 0, len(hosts))
	for _, h := range hosts {
		hostIDs = append(hostIDs, h.ID)
	}
	var conns []*anorak_model.AgentConnection
	if len(hosts) > 0 {
		if err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": doer.ID}).In("runner_id", hostIDs).Find(&conns); err != nil {
			return nil, err
		}
	}
	list := make([]*HostConnections, 0, len(hosts))
	for _, h := range hosts {
		hc := &HostConnections{
			ID: h.ID, Name: h.Name, Builtin: h.Builtin, Online: AgentHostOnline(h),
			SignIn:  slices.Contains(h.Capabilities.Extensions, agent.ExtensionEngineLogin),
			Engines: make([]EngineConnection, 0, len(h.Capabilities.Engines)),
		}
		for _, e := range h.Capabilities.Engines {
			ec := EngineConnection{Name: e.Name, Version: e.Version}
			if i := slices.IndexFunc(conns, func(c *anorak_model.AgentConnection) bool { return c.RunnerID == h.ID && c.Engine == e.Name }); i >= 0 {
				c := conns[i]
				connected := c.Status == anorak_model.ConnectionConnected
				ec.Connection = &ConnectionState{
					Connected: connected, Runnable: connected && slices.Contains(e.Logins, c.Login), Login: c.Login, Account: c.Account, Checked: c.CheckedUnix,
				}
			}
			hc.Engines = append(hc.Engines, ec)
		}
		list = append(list, hc)
	}
	return list, nil
}

// RunnableEngines are the engines the person can run on some host: signed in with a login that host supports.
func RunnableEngines(hosts []*HostConnections) []string {
	var engines []string
	for _, h := range hosts {
		for _, e := range h.Engines {
			if e.Connection != nil && e.Connection.Runnable && !slices.Contains(engines, e.Name) {
				engines = append(engines, e.Name)
			}
		}
	}
	return engines
}

// signInHosts are the hosts that map the doer and that they may sign in on, the built-in one first, then by name.
func signInHosts(ctx context.Context, doer *user_model.User) ([]*anorak_model.AgentRunner, error) {
	var hostIDs []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentHostUser)).Where(builder.Eq{"user_id": doer.ID}).Cols("host_id").Find(&hostIDs); err != nil {
		return nil, err
	}
	var hosts []*anorak_model.AgentRunner
	if len(hostIDs) > 0 {
		if err := db.GetEngine(ctx).In("id", hostIDs).Find(&hosts); err != nil {
			return nil, err
		}
	}
	may := make([]*anorak_model.AgentRunner, 0, len(hosts))
	for _, h := range hosts {
		if ok, err := MaySignInOnHost(ctx, h, doer); err != nil {
			return nil, err
		} else if ok {
			may = append(may, h)
		}
	}
	slices.SortFunc(may, func(a, b *anorak_model.AgentRunner) int {
		return cmp.Or(cmp.Compare(util.Iif(b.Builtin, 1, 0), util.Iif(a.Builtin, 1, 0)), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return may, nil
}

// RepoEngine is an engine of a repo's agent host, and whether the doer is signed in to it there with a login the host
// runs: what the create form offers.
type RepoEngine struct {
	EngineChoices
	Connected bool
}

// RepoAgentEngines lists the engines of the agent host of the doer's tasks in the repo with their sign-in to each; none
// without a host.
func RepoAgentEngines(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) ([]RepoEngine, error) {
	host, err := hostFor(ctx, repo, doer.ID)
	if err != nil || host == nil {
		return nil, err
	}
	engines := make([]RepoEngine, 0, len(host.Capabilities.Engines))
	for _, e := range host.Capabilities.Engines {
		logins, err := eligibleLogins(ctx, repo, doer.ID, e.Name)
		if err != nil {
			return nil, err
		}
		engines = append(engines, RepoEngine{EngineChoices: ModelChoicesOf([]agent.EngineInfo{e})[0], Connected: len(logins) > 0})
	}
	return engines, nil
}
