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
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// The home of docs/anorak/agents.md ("Home"): the prompt box and Overview, for the repos the doer may run agents in.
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
	Project                 bool // listed under Projects
}

// AgentHome is the doer's home: their repos (those with a task needing them first, then those running one, then by
// their latest change), their projects in the same order, Overview's lists and the agent hosts they may sign in on.
type AgentHome struct {
	Repos     []*HomeRepo
	Projects  []*HomeRepo
	More      bool // there may be more repos than shown: past the cap, or past the repos looked at
	Hosts     []*HostConnections
	Pulls     []*HomePull
	Failing   []*FailingRun
	Approvals []*HomeApproval
	MCPNeeds  []*HomeMCPNeed
	Paused    map[int64]PausedReason // a queued task's reason, by task ID
	Alerts    []*HomeAlert
}

// AgentsHome reads the doer's home from the task projection, never the journals. A repo shows when the doer may run
// its agents, which needs Code write; it reads only repos the doer can see, and pull requests only where the doer
// reads them. With a focus (FocusOf), Overview's pull requests and failing runs are read from the focused repos alone.
func AgentsHome(ctx context.Context, doer *user_model.User, focus []*HomeRepo) (*AgentHome, error) {
	listed, err := AgentRepos(ctx, doer)
	if err != nil {
		return nil, err
	}
	repos := listed.All()
	now := time.Now()
	needing, err := TasksNeedingByRepo(ctx, doer.ID, 0, now)
	if err != nil {
		return nil, err
	}
	waiting, listable, err := waitingRepos(ctx, doer, repos, needing)
	if err != nil {
		return nil, err
	}
	all := slices.Concat(repos, waiting)
	for _, r := range waiting {
		if listable[r.Repo.ID] {
			repos = append(repos, r)
		}
	}
	pullsFrom, failingFrom := all, repos
	if len(focus) > 0 { // read for the focus before their caps, its repos also past the listed ones
		pullsFrom, failingFrom = focus, focus
	}
	byID := make(map[int64]*repo_model.Repository, len(all))
	for _, r := range all {
		byID[r.Repo.ID] = r.Repo
	}
	pullRepos := map[int64]bool{}
	for _, r := range pullsFrom {
		byID[r.Repo.ID] = r.Repo
		if r.Perm.CanRead(unit_model.TypePullRequests) {
			pullRepos[r.Repo.ID] = true
		}
	}
	home := &AgentHome{More: listed.MoreRepos}
	if home.Pulls, err = homePulls(ctx, doer, byID, pullRepos); err != nil {
		return nil, err
	}
	if home.Paused, home.Alerts, err = homePaused(ctx, doer, byID); err != nil {
		return nil, err
	}
	ids := make([]int64, len(repos))
	for i, r := range repos {
		ids[i] = r.Repo.ID
	}
	running, updated, err := openTasksByRepo(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, r := range repos {
		r.NeedsYou, r.Running = needing[r.Repo.ID], running[r.Repo.ID]
		updated[r.Repo.ID] = max(updated[r.Repo.ID], r.Repo.UpdatedUnix)
	}
	var cut bool
	code, projects := splitProjects(repos)
	home.Repos, cut = SortHomeRepos(code, updated)
	home.More = home.More || cut
	home.Projects, _ = SortHomeRepos(projects, updated)
	home.Failing = homeFailingRuns(ctx, doer, failingFrom)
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

// openTasksByRepo are how many tasks run or wait to in each repo, anyone's, and when its open tasks last changed.
func openTasksByRepo(ctx context.Context, repoIDs []int64) (running map[int64]int, updated map[int64]timeutil.TimeStamp, err error) {
	running, updated = map[int64]int{}, map[int64]timeutil.TimeStamp{}
	if len(repoIDs) == 0 {
		return running, updated, nil
	}
	var rows []struct {
		RepoID  int64
		Status  agent.Status
		N       int
		Updated timeutil.TimeStamp
	}
	open := builder.In("repo_id", repoIDs).And(builder.Neq{"status": agent.StatusDone}, builder.Eq{"node_run_id": 0, "unlisted": false}) // node tasks are their runs'
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Select("repo_id, status, COUNT(*) AS n, MAX(updated_unix) AS updated").Where(open).GroupBy("repo_id, status").Find(&rows); err != nil {
		return nil, nil, err
	}
	for _, r := range rows {
		if r.Status == agent.StatusQueued || r.Status == agent.StatusRunning {
			running[r.RepoID] += r.N
		}
		updated[r.RepoID] = max(updated[r.RepoID], r.Updated)
	}
	return running, updated, nil
}

// HomeRepoLists are the doer's repos and their projects, each with whether there may be others past those looked at.
type HomeRepoLists struct {
	Repos, Projects         []*HomeRepo
	MoreRepos, MoreProjects bool
}

func (l *HomeRepoLists) All() []*HomeRepo { return slices.Concat(l.Projects, l.Repos) }

func splitProjects(all []*HomeRepo) (repos, projects []*HomeRepo) {
	for _, r := range all {
		if r.Project {
			projects = append(projects, r)
		} else {
			repos = append(repos, r)
		}
	}
	return repos, projects
}

// AgentRepos are the repos the doer may run agents in, of the homeReposLooked they own or collaborate on that changed
// last, and the same of projects, so neither crowds out the other.
func AgentRepos(ctx context.Context, doer *user_model.User) (*HomeRepoLists, error) {
	lists := &HomeRepoLists{}
	var err error
	if lists.Repos, lists.MoreRepos, err = agentRepos(ctx, doer, false); err != nil {
		return nil, err
	}
	lists.Projects, lists.MoreProjects, err = agentRepos(ctx, doer, true)
	return lists, err
}

func agentRepos(ctx context.Context, doer *user_model.User, projects bool) (repos []*HomeRepo, more bool, err error) {
	found, _, err := repo_model.SearchRepository(ctx, repo_model.SearchRepoOptions{
		AnorakProject:   optional.Some(projects),
		HideHiddenRepos: true,
		ListOptions:     db.ListOptions{PageSize: homeReposLooked},
		Actor:           doer,
		OwnerID:         doer.ID,
		Private:         true,
		Archived:        optional.Some(false),
		Mirror:          optional.Some(false),
		OrderBy:         db.SearchOrderByRecentUpdated,
	})
	if err != nil {
		return nil, false, err
	}
	repos = make([]*HomeRepo, 0, len(found))
	for _, repo := range found {
		if projects && repo.IsBeingCreated() { // one whose making was cut short is no project yet
			continue
		}
		r, err := homeRepoOf(ctx, doer, repo)
		if err != nil {
			return nil, false, err
		}
		if r != nil {
			r.Project = projects
			repos = append(repos, r)
		}
	}
	return repos, len(found) == homeReposLooked, nil
}

// waitingRepos are the repos past listed with a task asking the doer something where they may run agents (needing, by
// repo), which the AI sidebar's Needs you counts wherever they are
//; listable are those Home may list among its repos, every one
// but a hidden repo, as AgentRepos leaves those out.
func waitingRepos(ctx context.Context, doer *user_model.User, listed []*HomeRepo, needing map[int64]int) (waiting []*HomeRepo, listable map[int64]bool, err error) {
	counts := maps.Clone(needing)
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
	projects, err := anorak_model.ProjectsOf(ctx, ids)
	if err != nil {
		return nil, nil, err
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
			r.Project = projects[id] != nil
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

// HomeReposOf are the repos with these IDs as Home lists them, in that order, leaving out those gone and those whose
// agents the doer may no longer run.
func HomeReposOf(ctx context.Context, doer *user_model.User, ids []int64) ([]*HomeRepo, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	found, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	projects, err := anorak_model.ProjectsOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*HomeRepo, 0, len(ids))
	for _, id := range ids {
		if found[id] == nil {
			continue
		}
		r, err := homeRepoOf(ctx, doer, found[id])
		if err != nil {
			return nil, err
		}
		if r != nil {
			r.Project = projects[id] != nil
			out = append(out, r)
		}
	}
	return out, nil
}

// HomeRepoLink is Home with the repo picked in its prompt box, for the doer to add its other ?query to.
func HomeRepoLink(repo *repo_model.Repository) string {
	return setting.AppSubURL + "/?repo=" + util.PathEscapeSegments(repo.FullName())
}

// HomeRepoNamed is the repo named owner/name as Home offers it for a new task, wherever it stands among the doer's
// repos; nil for any other: a name that isn't one, a repo that isn't there or that the doer may not run agents in, a
// hidden repo, an empty repo or one with no default branch.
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
	if hidden, err := repo_model.IsHiddenRepo(ctx, repo.ID); err != nil || hidden {
		return nil, err
	}
	r, err := homeRepoOf(ctx, doer, repo)
	if err != nil || r == nil {
		return nil, err
	}
	r.Project, err = anorak_model.IsProject(ctx, repo.ID)
	return r, err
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
