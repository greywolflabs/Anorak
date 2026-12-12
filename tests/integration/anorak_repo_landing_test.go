// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakRepoLanding opens every repo on Code, its first tab, for everyone
//: the code page has an Ask Anorak button on a branch, and the
// old AI page's address sends whom may run the repo's agents to Home with the repo picked and shows readers the list.
func TestAnorakRepoLanding(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	require.NoError(t, user_model.SetUserSetting(t.Context(), 2, "anorak.repo_landing", "ai")) // a choice from before stays unread
	user2, user4, anon := loginUser(t, "user2"), loginUser(t, "user4"), emptyTestSession(t)
	const files = `<div id="repo-files-table"`
	tabs := func(session *TestSession, path string) []string {
		t.Helper()
		return NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body).Find(".overflow-menu-items > a.item").
			Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("href", "") })
	}

	for _, session := range []*TestSession{user2, user4, anon} {
		page := session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1"), http.StatusOK).Body.String()
		assert.Contains(t, page, files)
		links := tabs(session, "/user2/repo1/issues")
		assert.Equal(t, "/user2/repo1", links[0], "Code first, on the front page")
		assert.NotContains(t, links, "/user2/repo1/agents", "no AI tab")
	}
	code := user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/src/branch/master"), http.StatusOK).Body.String()
	assert.Contains(t, code, `href="/?repo=user2%2frepo1&amp;branch=master"`, "Ask Anorak")
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/src/branch/master/README.md"), http.StatusOK).Body.String(), `href="/?repo=user2%2frepo1&amp;branch=master&amp;path=README.md"`)
	assert.NotContains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/src/tag/v1.1"), http.StatusOK).Body.String(), "agent-ask-button", "a tag isn't a branch to work on")
	assert.NotContains(t, user4.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1"), http.StatusOK).Body.String(), "agent-ask-button", "they can't run its agents")

	assert.NotContains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings/appearance"), http.StatusOK).Body.String(), "repo_landing")
	user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/appearance/repo_landing", map[string]string{"repo_landing": "ai"}), http.StatusNotFound)

	for _, path := range []string{"/user2/repo1/agents", "/user2/repo1/agents/new"} {
		assert.Equal(t, "/?repo=user2/repo1&branch=branch2&ci_repo=user2%2Frepo2&issue=user2%2Frepo1%231&issue=org3%2Frepo3%232&path=README.md&pipeline=1",
			test.RedirectURL(user2.MakeRequest(t, NewRequest(t, "GET", path+"?branch=branch2&path=README.md&pipeline=1&ci_repo=user2/repo2&issue=%231&issue=org3/repo3%232&all=1"), http.StatusSeeOther)),
			"Home with the repo picked, what the box takes carried over and a bare issue number named in full")
		assert.Equal(t, "/?repo=user2/repo1", test.RedirectURL(user2.MakeRequest(t, NewRequest(t, "GET", path), http.StatusSeeOther)))
	}
	for _, path := range []string{"/user2/repo1/agents", "/user2/repo1/agents/new"} {
		for _, session := range []*TestSession{user2, user4} {
			assert.Equal(t, "/user2/repo1/agents/all?state=completed", test.RedirectURL(session.MakeRequest(t, NewRequest(t, "GET", path+"?state=completed"), http.StatusSeeOther)), "an old list link")
		}
	}
	for _, session := range []*TestSession{user4, anon} { // they read the code but can't run its agents
		assert.Contains(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents"), http.StatusOK).Body.String(), `id="repo-agent-tasks-wrap"`, "the task list")
		assert.Equal(t, "/user2/repo1/agents?issue=%231", test.RedirectURL(session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/new?issue=%231"), http.StatusSeeOther)))
	}
	user4.MakeRequest(t, NewRequest(t, "GET", "/user2/repo2/agents"), http.StatusNotFound) // a private repo they can't see
	user4.MakeRequest(t, NewRequest(t, "GET", "/user2/repo2/agents/new"), http.StatusNotFound)
}
