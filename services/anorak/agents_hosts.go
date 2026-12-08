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
	case anorak_model.HostLevelPersonal:
		return errHostRetired
	}
	return errBadHostScope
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
// for a repo that never chose one, the instance's default, the built-in host.
func RepoAgentHost(ctx context.Context, repo *repo_model.Repository) (*anorak_model.AgentRunner, error) {
	setting, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return nil, err
	}
	hostID := setting.EffectiveHostID(instance)
	if hostID == 0 {
		return nil, err
	}
	host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, hostID)
	if err != nil || !has || !hostUsableBy(host, repo) {
		return nil, err
	}
	return host, nil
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
	for _, h := range hosts {
		if h.Builtin { // it maps the owner, if it lists them, and nobody else
			lists, err := ownerListed(ctx, h)
			if err != nil {
				return nil, err
			}
			people[h.ID] = util.Iif(lists, 1, 0)
		}
	}
	return people, nil
}

func ownerListed(ctx context.Context, host *anorak_model.AgentRunner) (bool, error) {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil || instance.OwnerUserID == 0 {
		return false, err
	}
	return hostLists(ctx, host, instance.OwnerUserID)
}

// AgentHostMaps reports whether a host's fresh report maps the person to an OS user. A stale or missing report maps
// nobody.
func AgentHostMaps(ctx context.Context, host *anorak_model.AgentRunner, userID int64) (bool, error) {
	return hostMaps(ctx, host, userID)
}

// MaySignInOnHost reports whether the doer may sign in to engines on a host, and so see it on Settings → Agents: one
// not retiring whose latest report maps them, and that they'd trust with a login, as an admin of any repo can register
// a host claiming to map anyone. Those are the built-in host, an instance's host, and an organization's or repo's host
// that a repo whose agents they may run uses.
func MaySignInOnHost(ctx context.Context, host *anorak_model.AgentRunner, doer *user_model.User) (bool, error) {
	if !host.Active() {
		return false, nil
	}
	if listed, err := hostLists(ctx, host, doer.ID); err != nil || !listed {
		return false, err
	}
	if host.Builtin || host.Level == anorak_model.HostLevelInstance {
		return true, nil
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
		if !hostUsableBy(host, repo) {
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
// the instance's owner only.
func hostLists(ctx context.Context, host *anorak_model.AgentRunner, userID int64) (bool, error) {
	if host.Builtin {
		instance, err := anorak_model.GetAgentInstance(ctx)
		if err != nil || instance.OwnerUserID == 0 || userID != instance.OwnerUserID {
			return false, err
		}
	}
	return db.Exist[anorak_model.AgentHostUser](ctx, builder.Eq{"host_id": host.ID, "user_id": userID})
}

// hostServes is the placement check of dispatch and of every lease call: the host is the repo's, and it maps the
// turn's credential owner.
func hostServes(ctx context.Context, host *anorak_model.AgentRunner, repo *repo_model.Repository, credentialOwnerID int64) (bool, error) {
	assigned, err := RepoAgentHost(ctx, repo)
	if err != nil || assigned == nil || assigned.ID != host.ID {
		return false, err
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
