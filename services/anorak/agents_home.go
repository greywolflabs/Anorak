// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// The home of docs/anorak/agents.md ("Home"): the agent inbox of the repos the doer may run agents in.
const (
	homeReposLooked = 100 // the doer's most recently updated repos, of which the home shows those running agents
	homeRepos       = 30
)

// HomeRepo is a repo on the home, with how many of its tasks need the doer and how many run.
type HomeRepo struct {
	Repo                    *repo_model.Repository
	Perm                    access_model.Permission
	Admin                   bool // completes anyone's task there; others only their own
	ReadsActions, ReadsCode bool
	NeedsYou, Running       int
}

// AgentHome is the doer's home: their inbox, their repos (those with a task needing them first, then those running
// one, then by their latest change), and the agent hosts they may sign in on.
type AgentHome struct {
	Inbox     *AgentInbox
	Repos     []*HomeRepo
	More      bool // there may be more repos than shown: past the cap, or past the repos looked at
	Hosts     []*HostConnections
	Pulls     []*HomePull
	Failing   []*FailingRun
	Approvals []*HomeApproval
	MCPNeeds  []*HomeMCPNeed
	Paused    map[int64]string // a queued task's reason, by task ID
	Alerts    []*HomeAlert
}

// AgentsHome reads the doer's home from the task projection, never the journals. A repo shows when the doer may run
// its agents, which needs Code write; it reads only repos the doer can see, and pull requests only where the doer
// reads them.
func AgentsHome(ctx context.Context, doer *user_model.User) (*AgentHome, error) {
	repos, more, err := AgentRepos(ctx, doer)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	waiting, listable, err := waitingRepos(ctx, doer, repos, now)
	if err != nil {
		return nil, err
	}
	inboxRepos := slices.Concat(repos, waiting)
	for _, r := range waiting {
		if listable[r.Repo.ID] {
			repos = append(repos, r)
		}
	}
	pullRepos := map[int64]bool{}
	perms := map[int64]access_model.Permission{}
	for _, r := range inboxRepos {
		perms[r.Repo.ID] = r.Perm
		if r.Perm.CanRead(unit_model.TypePullRequests) {
			pullRepos[r.Repo.ID] = true
		}
	}
	home := &AgentHome{More: more}
	byID, admins := make(map[int64]*repo_model.Repository, len(inboxRepos)), map[int64]bool{}
	for _, r := range inboxRepos {
		byID[r.Repo.ID], admins[r.Repo.ID] = r.Repo, r.Admin
	}
	if home.Inbox, err = readAgentInbox(ctx, doer, byID, pullRepos, admins, now); err != nil {
		return nil, err
	}
	if err = markInboxDeletable(ctx, doer, home.Inbox, byID, perms); err != nil {
		return nil, err
	}
	if home.Pulls, err = homePulls(ctx, doer, byID, pullRepos); err != nil {
		return nil, err
	}
	if home.Paused, home.Alerts, err = homePaused(ctx, doer, byID); err != nil {
		return nil, err
	}
	counts, updated := map[int64]*HomeRepo{}, map[int64]timeutil.TimeStamp{}
	for _, r := range repos {
		counts[r.Repo.ID], updated[r.Repo.ID] = r, r.Repo.UpdatedUnix
	}
	for group, rows := range home.Inbox.Groups {
		for _, row := range rows {
			if r := counts[row.Task.RepoID]; r != nil { // a store's rows count for no listed repo
				switch InboxGroup(group) {
				case InboxNeedsYou:
					r.NeedsYou++
				case InboxRunning:
					r.Running++
				}
			}
			updated[row.Task.RepoID] = max(updated[row.Task.RepoID], row.Task.UpdatedUnix)
		}
	}
	var cut bool
	home.Repos, cut = SortHomeRepos(repos, updated)
	home.More = home.More || cut
	home.Failing = homeFailingRuns(ctx, doer, repos)
	if home.Approvals, err = homeApprovalList(ctx, doer); err != nil {
		log.Error("%s agents home: approvals: %v", logPrefix, err) // the rest of Home still shows
	}
	if home.MCPNeeds, err = homeMCPNeedList(ctx, doer); err != nil {
		log.Error("%s agents home: MCP connection needs: %v", logPrefix, err)
	}
	if home.Hosts, err = AgentConnections(ctx, doer); err != nil {
		return nil, err
	}
	return home, nil
}

// AgentRepos are the repos the doer may run agents in, of the homeReposLooked they own or collaborate on that changed
// last; more says there may be others past those.
func AgentRepos(ctx context.Context, doer *user_model.User) (repos []*HomeRepo, more bool, err error) {
	found, _, err := repo_model.SearchRepository(ctx, repo_model.SearchRepoOptions{
		HideOwnStores: true,
		ListOptions:   db.ListOptions{PageSize: homeReposLooked},
		Actor:         doer,
		OwnerID:       doer.ID,
		Private:       true,
		Archived:      optional.Some(false),
		Mirror:        optional.Some(false),
		OrderBy:       db.SearchOrderByRecentUpdated,
	})
	if err != nil {
		return nil, false, err
	}
	repos = make([]*HomeRepo, 0, len(found))
	for _, repo := range found {
		r, err := homeRepoOf(ctx, doer, repo)
		if err != nil {
			return nil, false, err
		}
		if r != nil {
			repos = append(repos, r)
		}
	}
	return repos, len(found) == homeReposLooked, nil
}

// waitingRepos are the repos past listed with a task asking the doer something where they may run agents, which the
// AI sidebar's Needs you counts wherever they are; listable
// are those Home may list among its repos, every one but an own pipeline store, as AgentRepos leaves those out.
func waitingRepos(ctx context.Context, doer *user_model.User, listed []*HomeRepo, now time.Time) (waiting []*HomeRepo, listable map[int64]bool, err error) {
	counts, err := TasksNeedingByRepo(ctx, doer.ID, 0, now)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range listed {
		delete(counts, r.Repo.ID)
	}
	if len(counts) == 0 {
		return nil, nil, nil
	}
	ids := slices.Sorted(maps.Keys(counts))
	found, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	var plain []int64
	if err := db.GetEngine(ctx).Table("repository").Where(builder.In("`repository`.id", ids).And(repo_model.NotHiddenRepoCond())).Cols("`repository`.id").Find(&plain); err != nil {
		return nil, nil, err
	}
	listable = make(map[int64]bool, len(plain))
	for _, id := range plain {
		listable[id] = true
	}
	for _, id := range ids {
		if found[id] == nil {
			continue
		}
		r, err := homeRepoOf(ctx, doer, found[id])
		if err != nil {
			return nil, nil, err
		}
		if r != nil {
			waiting = append(waiting, r)
		}
	}
	return waiting, listable, nil
}

// homeRepoOf is the repo as Home lists it, nil when the doer may not run its agents.
func homeRepoOf(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (*HomeRepo, error) {
	if !repo.UnitEnabled(ctx, unit_model.TypeAgents) {
		return nil, nil //nolint:nilnil // before the costlier permission; nil is "not listed"
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return nil, err
	}
	if can, err := CanRunAgents(ctx, doer, perm, repo); err != nil || !can {
		return nil, err
	}
	return &HomeRepo{Repo: repo, Perm: perm, Admin: perm.IsAdmin(), ReadsActions: perm.CanRead(unit_model.TypeActions), ReadsCode: perm.CanRead(unit_model.TypeCode)}, nil
}

// HomeRepoLink is Home with the repo picked in its prompt box, for the doer to add its other ?query to.
func HomeRepoLink(repo *repo_model.Repository) string {
	return setting.AppSubURL + "/?repo=" + util.PathEscapeSegments(repo.FullName())
}

// HomeRepoNamed is the repo named owner/name as Home offers it for a new task, wherever it stands among the doer's
// repos; nil for any other: a name that isn't one, a repo that isn't there or that the doer may not run agents in, an
// own pipeline store, an empty repo or one with no default branch.
func HomeRepoNamed(ctx context.Context, doer *user_model.User, fullName string) (*HomeRepo, error) {
	owner, name, ok := strings.Cut(fullName, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return nil, nil //nolint:nilnil // nil is "not offered"
	}
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, owner, name)
	if err != nil {
		if repo_model.IsErrRepoNotExist(err) {
			err = nil
		}
		return nil, err
	}
	if repo.IsEmpty || repo.DefaultBranch == "" {
		return nil, nil //nolint:nilnil // nil is "not offered"
	}
	if code, err := anorak_model.CreatedFor(ctx, repo.ID); err != nil || code != 0 {
		return nil, err
	}
	return homeRepoOf(ctx, doer, repo)
}

// SortHomeRepos orders the repos with a task needing the doer first, then those running one, then by their latest
// change (updated, by repo ID), and keeps the first homeRepos; cut says it left some out.
func SortHomeRepos(repos []*HomeRepo, updated map[int64]timeutil.TimeStamp) ([]*HomeRepo, bool) {
	slices.SortStableFunc(repos, func(a, b *HomeRepo) int {
		return cmp.Or(
			cmpTrue(a.NeedsYou > 0, b.NeedsYou > 0),
			cmpTrue(a.Running > 0, b.Running > 0),
			cmp.Compare(updated[b.Repo.ID], updated[a.Repo.ID]),
		)
	})
	if len(repos) > homeRepos {
		return repos[:homeRepos], true
	}
	return repos, false
}

// cmpTrue sorts true first.
func cmpTrue(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}
