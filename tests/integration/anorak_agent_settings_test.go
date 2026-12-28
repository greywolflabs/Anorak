// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentSettingsPage switches agents on and off and chooses who uses them on the admin Agents page, which
// takes effect without a restart.
func TestAnorakAgentSettingsPage(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	admin, owner := loginUser(t, "user1"), loginUser(t, "user2")
	const page = "/-/admin/agents"
	save := func(values map[string]string) string {
		admin.MakeRequest(t, NewRequestWithValues(t, "POST", page+"/settings", values), http.StatusSeeOther)
		return admin.GetCookieFlashMessage().ErrorMsg
	}
	policy := func() string {
		instance, err := anorak_model.GetAgentInstance(ctx)
		require.NoError(t, err)
		return instance.Policy
	}

	assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), `id="agents-enabled" name="enabled" type="checkbox">`)
	loginUser(t, "user4").MakeRequest(t, NewRequestWithValues(t, "POST", page+"/settings", map[string]string{"enabled": "on"}), http.StatusForbidden)
	assert.False(t, anorak_service.AgentsOn(ctx))

	assert.Empty(t, save(map[string]string{"enabled": "on", "policy": "writers"}))
	assert.True(t, anorak_service.AgentsOn(ctx), "on at once")
	assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings"), http.StatusOK).Body.String(), `name="enable_agents"`)

	assert.NotEmpty(t, save(map[string]string{"enabled": "on", "policy": "owner"}), "the owner policy needs an owner")
	assert.Equal(t, anorak_model.AgentPolicyWriters, policy())
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	assert.Empty(t, save(map[string]string{"enabled": "on", "policy": "owner"}))
	assert.Equal(t, anorak_model.AgentPolicyOwner, policy())
	assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "Only the instance's owner, user2")
	assert.NotEmpty(t, save(map[string]string{"enabled": "on", "policy": "everyone"}))

	t.Run("SetInAppIni", func(t *testing.T) {
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
		body := admin.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String()
		assert.Contains(t, body, `name="enabled" type="checkbox" disabled>`)
		assert.Contains(t, body, "Set by ENABLED")
		assert.Empty(t, save(map[string]string{"policy": "owner"}))
		instance, err := anorak_model.GetAgentInstance(ctx)
		require.NoError(t, err)
		assert.True(t, instance.Enabled, "the saved switch stays as it was")
		assert.False(t, anorak_service.AgentsOn(ctx), "app.ini decides")
	})

	assert.Empty(t, save(map[string]string{"policy": "owner"}))
	assert.False(t, anorak_service.AgentsOn(ctx), "off at once")
	assert.NotContains(t, owner.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings"), http.StatusOK).Body.String(), `name="enable_agents"`)
}

// TestAnorakPullReviewSettingsSection: the Pull request reviews section of Settings → Agents → Host, whose saves never
// change another person's reviewers or approval, and whose takeover is one save.
func TestAnorakPullReviewSettingsSection(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance)))
	t.Cleanup(func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.AgentRepoSetting), new(anorak_model.AgentProfile)))
	})
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	enableAnorakAgents(t, 1)
	user2, user4 := loginUser(t, "user2"), loginUser(t, "user4")
	scopes := []auth_model.AccessTokenScope{auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository}
	reviewers := func(s *TestSession) (claude, codex string) { // a reviewer on each engine, both in the person's Reviewers
		token := getTokenForLoggedInUser(t, s, scopes...)
		var ids []int64
		for _, engine := range []string{"claude", "codex"} {
			var p api.AgentProfile
			body := api.CreateAgentProfileOption{Name: "PR " + engine, Engine: engine}
			DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/agents/profiles", body).AddTokenAuth(token), http.StatusCreated), &p)
			ids = append(ids, p.ID)
		}
		MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/user/agents/lists", api.AgentLists{Coding: []int64{}, Reviewers: ids}).AddTokenAuth(token), http.StatusOK)
		return strconv.FormatInt(ids[0], 10), strconv.FormatInt(ids[1], 10)
	}
	const page = "/user2/repo1/settings/agents"
	save := func(s *TestSession, values url.Values) string {
		t.Helper()
		s.MakeRequest(t, NewRequestWithURLValues(t, "POST", page+"/pull-reviews", values), http.StatusOK)
		return s.GetCookieFlashMessage().ErrorMsg
	}
	saved := func() *anorak_service.PullReviewSettings {
		s, err := anorak_service.GetRepoPullReviews(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}))
		require.NoError(t, err)
		return s
	}
	ids := func(s *anorak_service.PullReviewSettings) (out []string) {
		for _, p := range s.Reviewers {
			out = append(out, strconv.FormatInt(p.ID, 10))
		}
		return out
	}

	switchedOff := test.MockVariableValue(&setting.AnorakAgents.PullReviews, false) // a server without the feature
	assert.NotContains(t, user2.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "Pull request reviews")
	user2.MakeRequest(t, NewRequestWithValues(t, "POST", page+"/pull-reviews", map[string]string{"enabled": "on"}), http.StatusNotFound)
	switchedOff()
	defer agent.MockPullReviewVersions("codex", nil)() // an engine that can't review pull requests yet
	defer agent.MockPullReviewVersions("claude", []string{"2.5."})()
	c2, x2 := reviewers(user2)

	body := user2.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String()
	at := strings.Index(body, ">Pull request reviews</h4>")
	assert.True(t, strings.Index(body, ">Agent host</h4>") < at && at < strings.Index(body, ">Where agents work</h4>"), "between Agent host and Workspace")
	assert.Contains(t, body, "People with write access and the pull request's author can ask")
	assert.Contains(t, body, `agent-hosts/#accounts-and-terms`)
	assert.Contains(t, body, `name="reviewers" value="`+c2+`"`)
	assert.NotContains(t, body, `name="reviewers" value="`+x2+`"`, "codex can't review pull requests")
	assert.Contains(t, body, "Codex reviewers can't review pull requests yet.")

	assert.Equal(t, "Tick at least one reviewer", save(user2, url.Values{"enabled": {"on"}, "run_as": {"2"}, "run_as_was": {"0"}}))
	assert.Empty(t, save(user2, url.Values{"enabled": {"on"}, "run_as": {"2"}, "run_as_was": {"0"}, "reviewers": {c2}, "count_approval": {"on"}, "skip_drafts": {"on"}, "review_new_commits": {"on"}}))
	s := saved()
	assert.True(t, s.Enabled && s.CountApproval && s.SkipDrafts)
	assert.Equal(t, int64(2), s.RunAs.ID)
	assert.Equal(t, []string{c2}, ids(s))
	token2 := getTokenForLoggedInUser(t, user2, scopes...)
	x2ID, _ := strconv.ParseInt(x2, 10, 64)
	MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/user/agents/lists", api.AgentLists{Coding: []int64{}, Reviewers: []int64{x2ID}}).AddTokenAuth(token2), http.StatusOK)
	assert.NotContains(t, user2.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), `name="reviewers" value="`+c2+`"`)
	assert.Empty(t, save(user2, url.Values{"enabled": {"on"}, "run_as": {"2"}, "run_as_was": {"2"}, "count_approval": {"on"}, "skip_drafts": {"on"}, "review_new_commits": {"on"}}))
	assert.Equal(t, []string{c2}, ids(saved()), "a reviewer taken out of the list stays until the ticks change")

	// a second admin sees user2's ticked reviewers disabled, never the rest of user2's list, and their save keeps them
	MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/repos/user2/repo1/collaborators/user4", api.AddCollaboratorOption{Permission: new(api.RepoWritePermission("admin"))}).AddTokenAuth(token2), http.StatusNoContent)
	c4, _ := reviewers(user4)
	body = user4.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String()
	assert.Contains(t, body, `id="pr-approval-2" checked disabled>`)
	assert.Contains(t, body, `name="reviewers" value="`+c2+`" checked disabled>`)
	assert.Contains(t, body, `name="reviewers" value="`+c4+`"  disabled>`, "user4's own, hidden until picked")
	assert.NotContains(t, body, `name="reviewers" value="`+x2+`"`)
	assert.Empty(t, save(user4, url.Values{"enabled": {"on"}, "run_as": {"2"}, "run_as_was": {"2"}, "reviewers": {c4}, "review_new_commits": {"on"}}))
	s = saved()
	assert.False(t, s.SkipDrafts)
	assert.True(t, s.Enabled && s.CountApproval, "user2's approval stays")
	assert.Equal(t, []string{c2}, ids(s))

	// picking themselves with their reviewer ticked takes over in one save; a page from before it is stale
	assert.Empty(t, save(user4, url.Values{"enabled": {"on"}, "run_as": {"4"}, "run_as_was": {"2"}, "reviewers": {c4}}))
	s = saved()
	assert.True(t, s.Enabled)
	assert.False(t, s.CountApproval, "the approval was user2's")
	assert.Equal(t, int64(4), s.RunAs.ID)
	assert.Equal(t, []string{c4}, ids(s))
	assert.Equal(t, "the settings changed meanwhile: read them and try again", save(user2, url.Values{"enabled": {"on"}, "run_as": {"2"}, "run_as_was": {"2"}, "reviewers": {c2}}))
	assert.Equal(t, int64(4), saved().RunAs.ID)
}
