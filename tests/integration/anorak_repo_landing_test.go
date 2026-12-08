// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	auth_model "gitea.dev/models/auth"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
)

// TestAnorakRepoLanding opens a repo on its AI workspace for whom may run its agents, on a browser's plain visit to
// its root, with the AI tab first and the Code tab on the default branch's files, unless they chose Code; everyone and
// everything else gets the code page, which has an Ask Anorak button on a branch.
func TestAnorakRepoLanding(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	user2 := loginUser(t, "user2")
	const files = `<div id="repo-files-table"`
	tabs := func(session *TestSession, path string) []string {
		t.Helper()
		return NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body).Find(".overflow-menu-items > a.item").
			Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("href", "") })
	}

	assert.Equal(t, "/user2/repo1/agents", test.RedirectURL(user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1"), http.StatusSeeOther)))
	assert.Equal(t, []string{"/user2/repo1/agents", "/user2/repo1/src/branch/master"}, tabs(user2, "/user2/repo1/issues")[:2], "AI first, Code on the files")
	code := user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/src/branch/master"), http.StatusOK).Body.String()
	assert.Contains(t, code, files)
	assert.Contains(t, code, `href="/user2/repo1/agents?branch=master"`, "Ask Anorak")
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/src/branch/master/README.md"), http.StatusOK).Body.String(), `href="/user2/repo1/agents?branch=master&amp;path=README.md"`)
	assert.NotContains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/src/tag/v1.1"), http.StatusOK).Body.String(), "agent-ask-button", "a tag isn't a branch to work on")

	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1?x=1"), http.StatusOK).Body.String(), files, "a query")
	assert.Contains(t, MakeRequest(t, NewRequest(t, "GET", "/user2/repo1").AddBasicAuth("user2"), http.StatusOK).Body.String(), files, "a script")
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
	assert.Contains(t, MakeRequest(t, NewRequest(t, "GET", "/user2/repo1").AddTokenAuth(token), http.StatusOK).Body.String(), files, "a bearer token, which the root doesn't take")
	for _, session := range []*TestSession{emptyTestSession(t), loginUser(t, "user4")} { // can't run the repo's agents
		page := session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1"), http.StatusOK).Body.String()
		assert.Contains(t, page, files)
		assert.NotContains(t, page, "agent-ask-button")
	}
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/repos", &api.CreateRepoOption{Name: "empty"}).
		AddTokenAuth(token), http.StatusCreated)
	user2.MakeRequest(t, NewRequest(t, "GET", "/user2/empty"), http.StatusOK) // nothing to work on yet

	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings/appearance"), http.StatusOK).Body.String(), `value="ai" checked`)
	user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/appearance/repo_landing", map[string]string{"repo_landing": "ai"}), http.StatusSeeOther)
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1"), http.StatusOK).Body.String(), files, "a message to show stays with the code page")
	user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/appearance/repo_landing", map[string]string{"repo_landing": "code"}), http.StatusSeeOther)
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1"), http.StatusOK).Body.String(), files, "they open repos on Code")
	assert.Equal(t, "/user2/repo1", tabs(user2, "/user2/repo1/issues")[0], "Code first")
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents"), http.StatusOK).Body.String(), `<a class="agent-where" href="/user2/repo1">`, "the box opens the root, which is Code for them")
	user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/appearance/repo_landing", map[string]string{"repo_landing": "files"}), http.StatusSeeOther)
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings/appearance"), http.StatusOK).Body.String(), `value="code" checked`, "an unknown choice changes nothing")
}
