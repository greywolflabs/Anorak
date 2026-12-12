// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakCIRepoPages checks that a CI repo shows its own icon and label, also in the repo pickers' search and the AI
// pages' repo box, and its Pipelines pages, not its AI pages, a notice on how its files' on: works until the user
// dismisses it.
func TestAnorakCIRepoPages(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	enableAnorakAgents(t, 2)
	repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), repo2))
	require.NoError(t, repo_service.UpdateRepositoryUnits(t.Context(), repo2, []repo_model.RepoUnit{{RepoID: repo2.ID, Type: unit.TypeActions, Config: &repo_model.ActionsConfig{}}}, nil)) // for its Pipelines tab
	sess := loginUser(t, "user2")
	page := func(link string) *HTMLDoc {
		return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body)
	}
	headerIcon := ".repo-header .flex-text-block > .repo-tile > .octicon-workflow" // grey until the person picks an icon

	ci := page("/user2/repo2/issues")
	assert.Equal(t, 1, ci.Find(headerIcon).Length())
	assert.Contains(t, ci.Find(".repo-header .ui.basic.label").Text(), "Pipeline repository")
	assert.Contains(t, page("/user2/repo2/pipelines").Find(".agent-ci-repo-notice").Text(), "The on: events in its pipeline files are suggestions")
	ai := page("/user2/repo2/agents/all")
	assert.Zero(t, ai.Find(".agent-ci-repo-notice").Length(), "not over the chat")
	assert.Equal(t, "Pipeline repository", ai.Find(".agent-where").AttrOr("data-tooltip-content", ""))
	assert.Equal(t, 1, ai.Find(".agent-where > .repo-tile > .octicon-workflow").Length())
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo2/agents/sidebar/setup", map[string]string{"color": "teal"}), http.StatusOK)
	ai = page("/user2/repo2/agents/all")
	assert.Equal(t, "Pipeline repository", ai.Find(".agent-where").AttrOr("data-tooltip-content", ""), "a colour keeps the box saying it's a pipeline repository")
	assert.Equal(t, 1, ai.Find(".agent-where > .repo-tile.repo-c-teal > .octicon-workflow").Length(), "and its icon until one is picked")

	code := page("/user2/repo1/issues")
	assert.Zero(t, code.Find(headerIcon).Length())
	assert.NotContains(t, code.Find(".repo-header").Text(), "Pipeline repository")
	assert.Zero(t, page("/user2/repo1/pipelines").Find(".agent-ci-repo-notice").Length(), "a code repo never shows it")
	assert.Zero(t, page("/user2/repo1/agents/all").Find(".agent-where[data-tooltip-content]").Length())

	resp := sess.MakeRequest(t, NewRequest(t, "GET", "/repo/search?uid=2&q=repo2&exclusive=true"), http.StatusOK)
	assert.Contains(t, resp.Body.String(), `"anorak_ci_repo":true`, "the pickers show it too")

	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/agents/ci-repo-notice", map[string]string{"redirect_to": "/user2/repo2/pipelines"}), http.StatusSeeOther)
	assert.Zero(t, page("/user2/repo2/pipelines").Find(".agent-ci-repo-notice").Length(), "dismissed for good")

	require.NoError(t, anorak_model.SetAgentInstance(t.Context(), 0, 1, anorak_model.AgentPolicyOwner))
	loginUser(t, "user4").MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/agents/ci-repo-notice", map[string]string{"redirect_to": "/"}), http.StatusSeeOther)
	dismissed, err := anorak_service.CIRepoNoticeDismissed(t.Context(), 4)
	require.NoError(t, err)
	assert.True(t, dismissed, "a reader whom the policy keeps from agents can dismiss it too")
}
