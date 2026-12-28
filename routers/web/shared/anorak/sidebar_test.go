// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/translation"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
)

func TestSidebarRows(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	mine := &repo_model.Repository{ID: 1, OwnerID: 5, OwnerName: "me", Name: "app"}
	team := &repo_model.Repository{ID: 2, OwnerID: 9, OwnerName: "team", Name: "site"}
	repos := newSidebarRepos()
	repos.add(mine, access_model.Permission{}, true)
	repos.add(team, access_model.Permission{}, false) // a pin's repo, where the doer only reads tasks
	task := func(repo, index int64, status agent.Status, ago time.Duration) *anorak_model.AgentTask {
		return &anorak_model.AgentTask{RepoID: repo, Index: index, Title: "t", Status: status, DriverID: 5, UpdatedUnix: timeutil.TimeStamp(now.Add(-ago).Unix())}
	}

	b := sidebarBuilder{locale: translation.MockLocale{}, now: now, doerID: 5, page: 1, sel: 3, repos: repos, where: true}
	assert.Equal(t, SidebarRow{
		Index: 3, RepoID: 1, Link: "/me/app", Where: "app", Title: "t", Dot: "yellow", Age: "agents.sidebar.age_hours:2",
		Reason: "agents.sidebar.tag_plan", Selected: true, Rename: true, Close: true, Archive: true,
	}, b.row(task(1, 3, agent.StatusPlanReady, 2*time.Hour)), "the doer's own task names its repo without the owner")
	assert.Equal(t, SidebarRow{
		Index: 3, RepoID: 2, Link: "/team/site", Where: "team/site", Title: "t", Dot: "blue", Age: "agents.sidebar.age_now", Stop: true,
	}, b.row(task(2, 3, agent.StatusRunning, 0)), "another repo's task of the same index isn't the page's; where the doer can't run agents its driver may still stop it, nothing else")

	b.where = false
	ended := task(1, 4, agent.StatusDone, 3*24*time.Hour)
	ended.Archived = true
	assert.Equal(t, SidebarRow{Index: 4, RepoID: 1, Link: "/me/app", Title: "t", Dot: "grey", Age: "agents.sidebar.age_days:3", Rename: true}, b.row(ended))
}

func TestSidebarRepoList(t *testing.T) {
	repo := func(id int64, updated timeutil.TimeStamp) *repo_model.Repository {
		return &repo_model.Repository{ID: id, UpdatedUnix: updated}
	}
	listed := []*anorak_service.HomeRepo{{Repo: repo(1, 30)}, {Repo: repo(2, 20)}, {Repo: repo(3, 10)}, {Repo: repo(4, 5)}, {Repo: repo(5, 4)}}
	page := repo(9, 1) // past Home's list, still shown
	needsYou := map[int64]int{3: 2}
	open := []*anorak_model.AgentTask{
		{RepoID: 3, Status: agent.StatusIdle},
		{RepoID: 2, Status: agent.StatusRunning, UpdatedUnix: 40},
		{RepoID: 5, Status: agent.StatusIdle, UpdatedUnix: 50}, // a task to review is the repo's latest change
	}
	got, cut := sidebarRepoList(listed, &anorak_service.HomeRepo{Repo: page}, needsYou, open)
	assert.False(t, cut)
	ids, counts, focus := []int64{}, []int{}, []bool{}
	for _, r := range got {
		ids, counts, focus = append(ids, r.Repo.ID), append(counts, r.NeedsYou), append(focus, r.CanFocus)
	}
	assert.Equal(t, []int64{3, 2, 5, 1, 4, 9}, ids, "needs you, then running, then the latest change")
	assert.Equal(t, []int{2, 0, 0, 0, 0, 0}, counts)
	assert.Equal(t, []bool{true, true, true, true, true, false}, focus, "the page's is listed for the page alone")
}

func TestSidebarLinkChoice(t *testing.T) {
	parts := func(keys ...string) []SidebarLink {
		links := make([]SidebarLink, 0, len(keys))
		for _, k := range keys {
			links = append(links, SidebarLink{Key: k})
		}
		return links
	}
	keys := func(links []SidebarLink) (out []string) {
		for _, l := range links {
			out = append(out, l.Key)
		}
		return out
	}
	offered := []string{"code", "issues", "pulls", "drive", "shell", "releases", "settings"} // what the doer may open here
	shown := func(setups map[int64]*anorak_model.AgentRepoSetup) []string {
		return keys(chosenLinks(parts(offered...), linkChoice(setups, 7)))
	}

	assert.Equal(t, []string{"code", "issues", "pulls", "drive", "shell"}, shown(nil), "the shipped links until a choice")
	assert.Equal(t, []string{"settings", "code"}, shown(map[int64]*anorak_model.AgentRepoSetup{
		7: {LinksSet: true, Links: []string{"settings", "gone", "packages", "code"}},
	}), "in the choice's order; unknown and missing parts left out")
	starting := &anorak_model.AgentRepoSetup{LinksSet: true, Links: []string{"releases"}}
	assert.Equal(t, []string{"releases"}, shown(map[int64]*anorak_model.AgentRepoSetup{0: starting}), "the person's starting set")
	assert.Equal(t, []string{"code"}, shown(map[int64]*anorak_model.AgentRepoSetup{0: starting, 7: {LinksSet: true, Links: []string{"code"}}}), "the repo's own choice first")
	assert.Equal(t, []string{"releases"}, shown(map[int64]*anorak_model.AgentRepoSetup{0: starting, 7: {}}), "a row without links of its own")
	assert.Empty(t, shown(map[int64]*anorak_model.AgentRepoSetup{7: {LinksSet: true}}), "all unticked")
	project := &anorak_model.Project{Name: "Home lab plans"}
	assert.Equal(t, []string{"code", "releases"}, shown(map[int64]*anorak_model.AgentRepoSetup{0: starting, 7: {Project: project}}), "a project keeps its Files whatever the starting set says")
	assert.Equal(t, []string{"drive"}, shown(map[int64]*anorak_model.AgentRepoSetup{0: starting, 7: {Project: project, LinksSet: true, Links: []string{"drive"}}}), "but not whatever its own says")
}
