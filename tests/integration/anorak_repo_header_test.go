// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"path"
	"slices"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakRepoHeader shows one AI tab for the repo's agent pages with its count, the Drive after Code, every other page
// as a tab in order, active on its page, Wiki only where the unit is on and readable, Settings kept in the bar; for whom may run the
// repo's agents the AI pages without the header, the workspace sidebar's links instead, Memory among them only for the
// instance owner; for readers the header and the AI pages' sub-menu once it has two entries.
func TestAnorakRepoHeader(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	session := loginUser(t, "user2")
	header := func(path string) *HTMLDoc {
		return NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body)
	}

	doc := header("/user2/repo1/src/branch/master") // the root opens on AI for them
	assert.Equal(t, 1, doc.Find(`.overflow-menu-items > a.item[href^="/user2/repo1/agents"]`).Length(), "one AI tab")
	assert.Equal(t, 1, doc.Find(`.overflow-menu-items > a.item[href="/user2/repo1/agents"]`).Length())
	assert.Equal(t, 1, doc.Find(`.overflow-menu-items > a.item[href="/user2/repo1/agents"] #repo-agents-waiting`).Length(), "with its count")
	assert.Equal(t, "/user2/repo1/drive", doc.Find(`.overflow-menu-items > a.item[href^="/user2/repo1/src"]`).Next().AttrOr("href", ""), "Drive right after Code")
	tabs := doc.Find(`.overflow-menu-items > a.item`).Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("href", "") })
	var rest []string
	for _, href := range tabs {
		if slices.Contains([]string{"projects", "releases", "packages", "activity", "wiki", "settings"}, path.Base(href)) {
			rest = append(rest, path.Base(href))
		}
	}
	assert.Equal(t, []string{"projects", "releases", "packages", "activity", "wiki", "settings"}, rest, "the fixture's wiki is on")
	assert.Equal(t, "/user2/repo1/settings", tabs[len(tabs)-1])
	assert.Equal(t, 1, doc.Find(`.overflow-menu-items > a.item[href="/user2/repo1/settings"][data-overflow-keep]`).Length())
	assert.Zero(t, doc.Find(`overflow-menu .ui.dropdown`).Length(), "no More menu")

	for _, page := range []string{"activity", "wiki"} {
		assert.Equal(t, 1, header("/user2/repo1/"+page).Find(`.overflow-menu-items > a.active.item[href="/user2/repo1/`+page+`"]`).Length())
	}

	ctx := t.Context()
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "no-wiki"}, true)
	require.NoError(t, err)
	assert.Zero(t, header("/user2/no-wiki/issues").Find(`a.item[href="/user2/no-wiki/wiki"]`).Length(), "new repos get no wiki")
	require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, repo, []repo_model.RepoUnit{{RepoID: repo.ID, Type: unit.TypeWiki, Config: new(repo_model.UnitConfig)}}, []unit.Type{unit.TypePackages, unit.TypeProjects}))
	doc = header("/user2/no-wiki/issues")
	assert.Equal(t, 1, doc.Find(`.overflow-menu-items > a.item[href="/user2/no-wiki/wiki"]`).Length())
	assert.Zero(t, doc.Find(`a.item[href="/user2/no-wiki/projects"], a.item[href="/user2/no-wiki/packages"]`).Length())

	repo61 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 61})
	repo61.IsPrivate = true // as everyone reads a public repo's wiki
	_, err = db.GetEngine(ctx).ID(repo61.ID).Cols("is_private").Update(repo61)
	require.NoError(t, err)
	_, err = db.GetEngine(ctx).ID(22).Cols("authorize").Update(&organization.Team{AccessMode: perm.AccessModeNone}) // user38's team: only its units
	require.NoError(t, err)
	require.NoError(t, repo_service.UpdateRepositoryUnits(ctx, repo61, []repo_model.RepoUnit{{RepoID: repo61.ID, Type: unit.TypeWiki, Config: new(repo_model.UnitConfig)}}, nil))
	doc = NewHTMLParser(t, loginUser(t, "user38").MakeRequest(t, NewRequest(t, "GET", "/org41/repo61/issues"), http.StatusOK).Body)
	assert.Zero(t, doc.Find(`a.item[href="/org41/repo61/wiki"]`).Length(), "a team without the wiki doesn't see it")

	for _, page := range []string{"", "/all", "/shell"} {
		doc = header("/user2/repo1/agents" + page)
		assert.Zero(t, doc.Find(`.repo-header, overflow-menu`).Length(), "the workspace fills the page under the top bar")
		assert.Equal(t, 1, doc.Find(`a.agent-where[href="/user2/repo1/src/branch/master"]`).Length(), "the box opens Code, not the AI page the root lands on")
	}
	assert.Equal(t, 1, doc.Find(`#agent-sidebar .agent-sidebar-links > a.active[href="/user2/repo1/agents/shell"]`).Length(), "the sidebar marks the page")

	const memory = `#agent-sidebar .agent-sidebar-links > a[href="/user2/repo1/agents/memory"]`
	doc = header("/user2/repo1/agents")
	assert.Equal(t, 1, doc.Find(`#agent-sidebar .agent-sidebar-links > a[href="/user2/repo1/agents/shell"]`).Length())
	assert.Zero(t, doc.Find(`nav.ui.secondary.menu`).Length(), "the sidebar instead of the sub-menu")
	assert.Equal(t, 1, doc.Find(memory).Length(), "user2 has memory, though nobody owns the instance yet")
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.AgentInstance)))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, anorak_model.SetAgentInstance(t.Context(), 0, 2, anorak_model.AgentPolicyWriters))
	assert.Equal(t, 1, header("/user2/repo1/agents").Find(memory).Length(), "the owner's")

	for i, session := range []*TestSession{loginUser(t, "user4"), emptyTestSession(t)} {
		doc = NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents"), http.StatusOK).Body)
		assert.Equal(t, 1, doc.Find(`.overflow-menu-items > a.active.item[href="/user2/repo1/agents"]`).Length(), "readers keep the header, on Tasks")
		assert.Zero(t, doc.Find(`.agent-where`).Length())
		if i == 0 {
			assert.Equal(t, 1, doc.Find(`nav.ui.secondary.menu a[href="/user2/repo1/agents/memory"]`).Length(), "a reader's sub-menu: Tasks and their own Memory")
		} else {
			assert.Zero(t, doc.Find(`nav.ui.secondary.menu`).Length(), "no sub-menu for one entry")
		}
	}
}
