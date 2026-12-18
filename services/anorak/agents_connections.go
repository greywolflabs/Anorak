// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"slices"
	"strings"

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
// their sign-in to each, which belongs to them on that host and to nobody else on it, and their model servers there.
type HostConnections struct {
	ID            int64              `json:"id"`
	Name          string             `json:"name"`
	Builtin       bool               `json:"builtin"`
	Own           bool               `json:"own,omitzero"` // the person's own host on a multi-user server
	Online        bool               `json:"online"`
	SignIn        bool               `json:"sign_in"` // it opens sign-in terminals
	Engines       []EngineConnection `json:"engines"`
	ServerEngines []ServerEngine     `json:"server_engines"` // those it runs on model servers, none for a host that checks none
	ModelServers  []ModelServerRow   `json:"model_servers"`
}

// EngineConnection is one engine of a host, with the person's sign-in to it there, if the host ever reported one, and
// the model servers it runs on there that answered their last check.
type EngineConnection struct {
	Name       string           `json:"name"`
	Version    string           `json:"version"`
	Problem    string           `json:"problem"`             // why the host can't run it now: agent.EngineMissing, agent.EngineTooOld, agent.EngineNeedsSetup or agent.EngineBadCPU
	MinVersion string           `json:"min_version"`         // the oldest version Anorak checked, for an engine too old
	FromList   bool             `json:"from_list,omitzero"`  // a site admin added it from the ACP list
	NoSignIn   bool             `json:"no_sign_in,omitzero"` // people sign in to it from the Terminal themselves
	Connection *ConnectionState `json:"connection"`
	Servers    []string         `json:"servers"`
}

// ServerEngine is an engine a host runs on model servers, and the kind of API it needs.
type ServerEngine struct {
	Name string                `json:"name"`
	Kind agent.ModelServerKind `json:"kind"`
}

// ModelServerRow is a model server as the page lists it: never its key.
type ModelServerRow struct {
	ID         int64                          `json:"id"`
	Name       string                         `json:"name"`
	Source     string                         `json:"source"` // own, or admin for the host admin's
	On         bool                           `json:"on"`     // the person left the admin's on; always for their own
	URL        string                         `json:"url"`
	Status     anorak_model.ModelServerStatus `json:"status"`
	Problem    string                         `json:"problem"`
	Checked    timeutil.TimeStamp             `json:"checked"`
	Answered   timeutil.TimeStamp             `json:"answered"`
	ModelCount int                            `json:"model_count"`
	Engines    []string                       `json:"engines"` // ticked
	Kinds      []agent.ModelServerKind        `json:"kinds"`   // those that worked in the last full check
	Usable     []string                       `json:"usable"`  // ticked, with their kind working, on this host
	KeySet     bool                           `json:"key_set"`
	UsedBy     int                            `json:"used_by"` // on the host page, the host's people who left the admin's on
	People     int                            `json:"people"`
}

// serverEnginesOf are the engines the host runs on model servers, none for a host that checks none.
func serverEnginesOf(h *anorak_model.AgentRunner) []ServerEngine {
	engines := []ServerEngine{}
	for _, e := range h.Capabilities.Engines {
		if h.Capabilities.RunsModelServers(e.Name) && runsModelServerChecks(h) {
			engines = append(engines, ServerEngine{Name: e.Name, Kind: agent.ModelServerKindOf(e.Name)})
		}
	}
	return engines
}

func serverRow(s *anorak_model.ModelServer, engines []ServerEngine, on bool) ModelServerRow {
	row := ModelServerRow{
		ID: s.ID, Name: s.Name, Source: serverSource(s), On: on, URL: s.URL, Status: s.Status, Problem: s.Problem, Checked: s.CheckedUnix, Answered: s.AnsweredUnix,
		ModelCount: len(s.Models), Engines: append([]string{}, s.Engines...), Kinds: append([]agent.ModelServerKind{}, s.Kinds...), Usable: []string{}, KeySet: s.KeyEnc != "",
	}
	for _, e := range engines {
		if s.Uses(e.Name) {
			row.Usable = append(row.Usable, e.Name)
		}
	}
	return row
}

// ConnectionState is the metadata the host reported of a sign-in: never a credential. Note is the engine's own line, for
// a failed check or an unusable sign-in, which only its owner sees.
type ConnectionState struct {
	Connected   bool               `json:"connected"`
	Runnable    bool               `json:"runnable"` // connected with a login the host still runs
	Login       agent.Login        `json:"login"`
	Account     string             `json:"account"`
	Checked     timeutil.TimeStamp `json:"checked"`
	Unusable    bool               `json:"unusable"` // signed in to an account the engine won't run for
	CheckFailed bool               `json:"check_failed"`
	Note        string             `json:"note"`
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
	var servers []*anorak_model.ModelServer
	var off []int64
	if len(hosts) > 0 {
		if err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": doer.ID, "model_server_id": 0}).In("runner_id", hostIDs).Find(&conns); err != nil {
			return nil, err
		}
		if err := db.GetEngine(ctx).In("owner_id", doer.ID, 0).In("runner_id", hostIDs).OrderBy("lower_name").Find(&servers); err != nil {
			return nil, err
		}
		slices.SortStableFunc(servers, func(a, b *anorak_model.ModelServer) int {
			return cmp.Compare(util.Iif(a.OwnerID == 0, 1, 0), util.Iif(b.OwnerID == 0, 1, 0))
		})
		if err := db.GetEngine(ctx).Table(new(anorak_model.ModelServerOff)).Where(builder.Eq{"user_id": doer.ID}).Cols("server_id").Find(&off); err != nil {
			return nil, err
		}
	}
	list := make([]*HostConnections, 0, len(hosts))
	for _, h := range hosts {
		hc := &HostConnections{
			ID: h.ID, Name: h.Name, Builtin: h.Builtin, Own: IsPersonHost(h) && h.OwnerID == doer.ID, Online: AgentHostOnline(h),
			SignIn:  slices.Contains(h.Capabilities.Extensions, agent.ExtensionEngineLogin),
			Engines: make([]EngineConnection, 0, len(h.Capabilities.Engines)), ServerEngines: serverEnginesOf(h), ModelServers: []ModelServerRow{},
		}
		for _, s := range servers {
			if s.RunnerID == h.ID && (s.OwnerID != 0 || !IsPersonHost(h)) {
				hc.ModelServers = append(hc.ModelServers, serverRow(s, hc.ServerEngines, s.OwnerID != 0 || !slices.Contains(off, s.ID)))
			}
		}
		for _, e := range h.Capabilities.Engines {
			ec := EngineConnection{Name: e.Name, Version: e.Version, Problem: e.Problem, Servers: []string{}}
			for _, s := range hc.ModelServers {
				if s.On && s.Status == anorak_model.ModelServerAnswers && slices.Contains(s.Usable, e.Name) {
					ec.Servers = append(ec.Servers, s.Name)
				}
			}
			if spec, ok := agent.EngineByName(e.Name); ok && spec.ACP != nil {
				ec.MinVersion, ec.FromList, ec.NoSignIn = spec.ACP.MinVersion, spec.FromList, !spec.Signs(agent.EngineLogin)
			}
			if i := slices.IndexFunc(conns, func(c *anorak_model.AgentConnection) bool { return c.RunnerID == h.ID && c.Engine == e.Name }); i >= 0 {
				c := conns[i]
				connected := c.Status == anorak_model.ConnectionConnected
				ec.Connection = &ConnectionState{
					Connected: connected, Runnable: connected && e.Problem == "" && slices.Contains(e.Logins, c.Login), Login: c.Login, Account: c.Account, Checked: c.CheckedUnix,
					Unusable: c.Status == anorak_model.ConnectionUnusable, CheckFailed: c.CheckFailed, Note: c.Note,
				}
			}
			hc.Engines = append(hc.Engines, ec)
		}
		list = append(list, hc)
	}
	return list, nil
}

// RunnableEngines are the engines the person can run on some host: signed in with a login that host supports, or
// through a model server of theirs there that answered its last check.
func RunnableEngines(hosts []*HostConnections) []string {
	var engines []string
	for _, h := range hosts {
		for _, e := range h.Engines {
			if (e.Connection != nil && e.Connection.Runnable || e.Problem == "" && len(e.Servers) > 0) && !slices.Contains(engines, e.Name) {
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

// RepoEngine is an engine of a repo's agent host, whether the doer is signed in to it there with a login the host
// runs, and their model servers it runs on there (Groups): what the create form offers. Connected is either, through
// a server that answered its last check.
type RepoEngine struct {
	EngineChoices
	Connected bool
	SignedIn  bool
}

// Runs reports whether the doer's agent of m can run on the engine now: signed in, or on its model server, which
// answered its last check.
func (e RepoEngine) Runs(m agent.AIModel) bool {
	if m.Engine != e.Name {
		return false
	}
	if m.Server == "" {
		return e.SignedIn
	}
	return slices.ContainsFunc(e.Groups, func(g ModelGroup) bool {
		return g.Answers && strings.EqualFold(g.Server, m.Server) && g.Source == m.ServerSource
	})
}

// RunsOn reports whether one of engines runs m.
func RunsOn(engines []RepoEngine, m agent.AIModel) bool {
	return slices.ContainsFunc(engines, func(e RepoEngine) bool { return e.Runs(m) })
}

// RepoAgentEngines lists the engines of the agent host of the doer's tasks in the repo with their sign-in to each and
// their model servers for it; none without a host.
func RepoAgentEngines(ctx context.Context, repo *repo_model.Repository, doer *user_model.User) ([]RepoEngine, error) {
	return repoAgentEngines(ctx, repo, doer.ID)
}

func repoAgentEngines(ctx context.Context, repo *repo_model.Repository, userID int64) ([]RepoEngine, error) {
	host, err := hostFor(ctx, repo, userID)
	if err != nil || host == nil {
		return nil, err
	}
	servers, err := hostModelServers(ctx, host, userID)
	if err != nil {
		return nil, err
	}
	engines := make([]RepoEngine, 0, len(host.Capabilities.Engines))
	for _, e := range host.Capabilities.Engines {
		logins, err := eligibleLogins(ctx, repo, userID, e.Name)
		if err != nil {
			return nil, err
		}
		r := RepoEngine{EngineChoices: ModelChoicesOf([]agent.EngineInfo{e})[0], SignedIn: len(logins) > 0 && e.Problem == ""}
		if groups := serverGroups(host, servers, e.Name); len(groups) > 0 {
			r.Groups = groups
		}
		r.Connected = r.SignedIn || slices.ContainsFunc(r.Groups, func(g ModelGroup) bool { return g.Answers })
		engines = append(engines, r)
	}
	return engines, nil
}
