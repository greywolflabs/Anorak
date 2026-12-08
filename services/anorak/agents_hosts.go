// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// hostUsersFresh is how long a host's report of the people it maps holds. Heartbeats come every agent.Heartbeat, so a
// host that missed a few is treated as mapping nobody until it reports again.
var hostUsersFresh = 3 * agent.Heartbeat

// ErrBadRunsIn is a placement other than a host or each person's own.
var ErrBadRunsIn = agentErr(http.StatusUnprocessableEntity, "invalid", "agents run on a host or on each person's own")

var (
	errHostRetired   = agentErr(http.StatusForbidden, "retired", "personal agent hosts are retired: register an agent host at the instance, organization or repository level")
	errHostNotUsable = agentErr(http.StatusUnprocessableEntity, "invalid", "this repository can't use that agent host")
	errBadHostScope  = agentErr(http.StatusUnprocessableEntity, "invalid", "agent hosts belong to the instance, an organization or a repository")
)

// checkHostScope requires a host or token to belong to a level that still exists. Personal hosts are retired.
func checkHostScope(ctx context.Context, scope anorak_model.HostScope) error {
	switch scope.Level {
	case anorak_model.HostLevelInstance:
		if scope.OwnerID == 0 && scope.RepoID == 0 {
			return nil
		}
	case anorak_model.HostLevelOrg:
		org, err := user_model.GetUserByID(ctx, scope.OwnerID)
		if user_model.IsErrUserNotExist(err) {
			return errRunnerUnauthorized
		}
		if err != nil {
			return err
		}
		if org.IsOrganization() && scope.RepoID == 0 {
			return nil
		}
	case anorak_model.HostLevelRepo:
		has, err := db.Exist[repo_model.Repository](ctx, builder.Eq{"id": scope.RepoID})
		if err != nil {
			return err
		}
		if has && scope.OwnerID == 0 {
			return nil
		}
		return errRunnerUnauthorized
	case anorak_model.HostLevelPerson:
		person, err := user_model.GetUserByID(ctx, scope.OwnerID)
		if user_model.IsErrUserNotExist(err) {
			return errRunnerUnauthorized
		}
		if err != nil {
			return err
		}
		if person.IsIndividual() && scope.RepoID == 0 {
			return nil
		}
		return errRunnerUnauthorized
	case anorak_model.HostLevelPersonal:
		return errHostRetired
	}
	return errBadHostScope
}

// checkRegistrationScope is checkHostScope for registration tokens and registering: a person's host is the server's to
// make, never registered.
func checkRegistrationScope(ctx context.Context, scope anorak_model.HostScope) error {
	if scope.Level == anorak_model.HostLevelPerson {
		return errBadHostScope
	}
	return checkHostScope(ctx, scope)
}

// hostOnlyMaps is the one person a host maps whatever it reports: the instance's owner for the built-in host (0 for
// nobody) and the owner of a person's host. ok is false for a host that maps whom it reports.
func hostOnlyMaps(host *anorak_model.AgentRunner, instance *anorak_model.AgentInstance) (userID int64, ok bool) {
	switch {
	case host.Builtin:
		return instance.OwnerUserID, true
	case host.Level == anorak_model.HostLevelPerson:
		return host.OwnerID, true
	}
	return 0, false
}

// hostUsableBy reports whether a repo may use a host: an active one of the instance, of the repo's organization, or
// of the repo. A retiring host is no repo's.
func hostUsableBy(host *anorak_model.AgentRunner, repo *repo_model.Repository) bool {
	return host.Active() && hostLevelFits(host, repo)
}

// hostLevelFits reports whether the host's level covers the repo, whatever the host's state.
func hostLevelFits(host *anorak_model.AgentRunner, repo *repo_model.Repository) bool {
	switch host.Level {
	case anorak_model.HostLevelInstance:
		return true
	case anorak_model.HostLevelOrg:
		return host.OwnerID == repo.OwnerID
	case anorak_model.HostLevelRepo:
		return host.RepoID == repo.ID
	}
	return false
}

// RepoAgentHost is the host a repo's agents run on, while the repo may still use it: the one its settings name, or
// for a repo that never chose one, the instance's default, the built-in host. A repo whose agents run in each person's
// own host has none: hostFor names the person's.
func RepoAgentHost(ctx context.Context, repo *repo_model.Repository) (*anorak_model.AgentRunner, error) {
	return hostFor(ctx, repo, 0)
}

// RepoAgentHostFor is the host the person's tasks in the repo run on: the person's own for a repo whose agents run in
// each person's own host, else the repo's. nil when there is none they may use.
func RepoAgentHostFor(ctx context.Context, repo *repo_model.Repository, personID int64) (*anorak_model.AgentRunner, error) {
	return hostFor(ctx, repo, personID)
}

// hostFor is the host the person's tasks in the repo run on, while it may still run them: the person's own for a repo
// whose agents run in each person's own host, else the repo's.
func hostFor(ctx context.Context, repo *repo_model.Repository, personID int64) (*anorak_model.AgentRunner, error) {
	setting, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return nil, err
	}
	hostID, err := hostIDFor(ctx, setting, instance, personID)
	if err != nil || hostID == 0 {
		return nil, err
	}
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, hostID)
	if err != nil || !has || !hostRunsFor(host, repo, setting.RunsPersonal(instance), personID) {
		return nil, err
	}
	return host, nil
}

// hostRunsFor reports whether the host may run the person's tasks in the repo: their own, active, when the repo runs
// its agents in each person's own host, else one the repo may use.
func hostRunsFor(host *anorak_model.AgentRunner, repo *repo_model.Repository, personal bool, personID int64) bool {
	if personal {
		return host.Active() && IsPersonHost(host) && host.OwnerID == personID
	}
	return hostUsableBy(host, repo)
}

// hostIDFor is the host the repo's settings give the person's tasks, even one it can't use anymore: the person's own,
// retiring or not, or the repo's.
func hostIDFor(ctx context.Context, setting *anorak_model.AgentRepoSetting, instance *anorak_model.AgentInstance, personID int64) (int64, error) {
	if !setting.RunsPersonal(instance) {
		return setting.EffectiveHostID(instance), nil
	}
	if personID == 0 {
		return 0, nil
	}
	var ids []int64
	err := db.GetEngine(ctx).Table(new(anorak_model.AgentRunner)).Where(PersonHostScope(personID).Cond()).OrderBy("id").Limit(1).Cols("id").Find(&ids)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	return ids[0], nil
}

// UsableAgentHosts lists the hosts a repo may use: the instance's, its organization's and its own, none retiring.
func UsableAgentHosts(ctx context.Context, repo *repo_model.Repository) ([]*anorak_model.AgentRunner, error) {
	cond := builder.Or(
		builder.Eq{"level": anorak_model.HostLevelInstance},
		builder.Eq{"level": anorak_model.HostLevelOrg, "owner_id": repo.OwnerID},
		builder.Eq{"level": anorak_model.HostLevelRepo, "repo_id": repo.ID},
	)
	var hosts []*anorak_model.AgentRunner
	return hosts, db.GetEngine(ctx).Where(cond).And(builder.Neq{"state": anorak_model.HostRetiring}).OrderBy("id").Find(&hosts)
}

// SetRepoAgentHost assigns a repo's host, 0 for none. Only a host the repo may use can be assigned, so knowing a host's
// ID gives nothing. Turns running on a host the repo leaves are fenced by the lease check.
func SetRepoAgentHost(ctx context.Context, repo *repo_model.Repository, hostID int64) error {
	if hostID != 0 {
		host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, hostID)
		if err != nil {
			return err
		}
		if !has || !hostUsableBy(host, repo) {
			return errHostNotUsable
		}
	}
	return anorak_model.SetAgentRepoHost(ctx, repo.ID, hostID)
}

// SetRepoRunsPersonal has the repo's agents run in each person's own host, on a multi-user install only. Picking a host
// again ends it. Turns running on the host the repo leaves are fenced by the lease check, and its heartbeats save the
// work its folders hold, as when a repo moves to another host.
func SetRepoRunsPersonal(ctx context.Context, repo *repo_model.Repository) error {
	if err := checkMulti(ctx); err != nil {
		return err
	}
	return anorak_model.SetAgentRepoRunsPersonal(ctx, repo.ID)
}

// SetAgentRunsIn sets where the agents of repos that never chose a host run: the instance's default host, or each
// person's own host, which only a multi-user install has.
func SetAgentRunsIn(ctx context.Context, runsIn string) error {
	switch runsIn {
	case anorak_model.RunsInHost:
	case anorak_model.RunsInPersonal:
		if err := checkMulti(ctx); err != nil {
			return err
		}
	default:
		return ErrBadRunsIn
	}
	return anorak_model.SetAgentRunsIn(ctx, runsIn)
}

func checkMulti(ctx context.Context) error {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return err
	}
	if !instance.Multi() {
		return errNotMulti
	}
	return nil
}

// RepoRunsPersonal reports whether the repo's agents run in each person's own host.
func RepoRunsPersonal(ctx context.Context, repo *repo_model.Repository) (bool, error) {
	setting, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return false, err
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return false, err
	}
	return setting.RunsPersonal(instance), nil
}

// SetRepoWorkspaceMode sets where the repo's new tasks write code.
func SetRepoWorkspaceMode(ctx context.Context, repo *repo_model.Repository, mode agent.WorkspaceMode) error {
	if !mode.Valid() {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "the workspace mode is worktree or project")
	}
	return anorak_model.SetAgentRepoWorkspaceMode(ctx, repo.ID, mode)
}

// AgentHostOnline reports whether a host reported recently enough to take work. An offline host's turns stay queued.
func AgentHostOnline(host *anorak_model.AgentRunner) bool {
	return time.Since(host.UsersUnix.AsTime()) < hostUsersFresh
}

// AgentHostPeople counts the people each host's latest report maps.
func AgentHostPeople(ctx context.Context, hosts []*anorak_model.AgentRunner) (map[int64]int, error) {
	ids := make([]int64, 0, len(hosts))
	for _, h := range hosts {
		ids = append(ids, h.ID)
	}
	var rows []struct {
		HostID int64
		N      int
	}
	if len(ids) > 0 {
		if err := db.GetEngine(ctx).Table(new(anorak_model.AgentHostUser)).Select("host_id, COUNT(*) AS n").In("host_id", ids).GroupBy("host_id").Find(&rows); err != nil {
			return nil, err
		}
	}
	people := make(map[int64]int, len(rows))
	for _, r := range rows {
		people[r.HostID] = r.N
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return nil, err
	}
	for _, h := range hosts {
		if only, ok := hostOnlyMaps(h, instance); ok { // it maps that one person, if it lists them, and nobody else
			lists, err := hostLists(ctx, h, only)
			if err != nil {
				return nil, err
			}
			people[h.ID] = util.Iif(lists && only != 0, 1, 0)
		}
	}
	return people, nil
}

// AgentHostMaps reports whether a host's fresh report maps the person to an OS user. A stale or missing report maps
// nobody.
func AgentHostMaps(ctx context.Context, host *anorak_model.AgentRunner, userID int64) (bool, error) {
	return hostMaps(ctx, host, userID)
}

// MaySignInOnHost reports whether the doer may sign in to engines on a host, and so see it on Settings → Agents: one
// not retiring whose latest report maps them, and that they'd trust with a login, as an admin of any repo can register
// a host claiming to map anyone. Those are the built-in host, an instance's host, their own host, and an organization's
// or repo's host that a repo whose agents they may run uses.
func MaySignInOnHost(ctx context.Context, host *anorak_model.AgentRunner, doer *user_model.User) (bool, error) {
	if !host.Active() {
		return false, nil
	}
	if listed, err := hostLists(ctx, host, doer.ID); err != nil || !listed {
		return false, err
	}
	if host.Builtin || host.Level == anorak_model.HostLevelInstance || host.Level == anorak_model.HostLevelPerson {
		return true, nil // a person's host lists its owner only
	}
	var repoIDs []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentRepoSetting)).Where(builder.Eq{"host_id": host.ID}).Cols("repo_id").Find(&repoIDs); err != nil {
		return false, err
	}
	for _, id := range repoIDs {
		repo, err := repo_model.GetRepositoryByID(ctx, id)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return false, err
		}
		if uses, err := RepoAgentHost(ctx, repo); err != nil { // its host_id stays while it runs in each person's own
			return false, err
		} else if uses == nil || uses.ID != host.ID {
			continue
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
		if err != nil {
			return false, err
		}
		if ok, err := CanRunAgents(ctx, doer, perm, repo); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// hostMaps reports whether a host's fresh report maps the person to an OS user. A stale or missing report maps nobody.
func hostMaps(ctx context.Context, host *anorak_model.AgentRunner, userID int64) (bool, error) {
	if !AgentHostOnline(host) {
		return false, nil
	}
	return hostLists(ctx, host, userID)
}

// hostLists reports whether the host's latest report maps the user. Whatever its config says, the built-in host maps
// the instance's owner only, and a person's host its owner only.
func hostLists(ctx context.Context, host *anorak_model.AgentRunner, userID int64) (bool, error) {
	if host.Builtin || host.Level == anorak_model.HostLevelPerson {
		instance, err := anorak_model.GetAgentInstance(ctx)
		if err != nil {
			return false, err
		}
		if only, _ := hostOnlyMaps(host, instance); only == 0 || userID != only {
			return false, nil
		}
	}
	return db.Exist[anorak_model.AgentHostUser](ctx, builder.Eq{"host_id": host.ID, "user_id": userID})
}

// hostServes is the placement check of dispatch and of every lease call: the host is the one the driver's tasks in the
// repo run on, it maps the turn's credential owner, and a person's host runs its owner's turns only.
func hostServes(ctx context.Context, host *anorak_model.AgentRunner, repo *repo_model.Repository, driverID, credentialOwnerID int64) (bool, error) {
	assigned, err := hostFor(ctx, repo, driverID)
	if err != nil || assigned == nil || assigned.ID != host.ID {
		return false, err
	}
	if IsPersonHost(assigned) && (assigned.OwnerID != driverID || assigned.OwnerID != credentialOwnerID) {
		return false, nil
	}
	return hostMaps(ctx, assigned, credentialOwnerID)
}

// checkHostUsers refuses a report of the people a host maps that the server can't take, such as two people on one OS
// user, which would put them on the same side of the boundary.
func checkHostUsers(users []agent.HostUser, format int) error {
	if err := agent.ValidateHostUsers(users, format); err != nil {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%v", err)
	}
	return nil
}
