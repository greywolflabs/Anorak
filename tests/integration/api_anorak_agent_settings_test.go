// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakAgentSettings: memory, a repo's workspace and upstream settings and per-repo defaults over the API,
// each for whom its page is.
func TestAPIAnorakAgentSettings(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.AgentInstance)))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, anorak_model.SetAgentInstance(t.Context(), 0, 2, anorak_model.AgentPolicyWriters))
	connectAnorakEngine(t, 1, 2)
	scopes := []auth_model.AccessTokenScope{auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository}
	token2 := getTokenForLoggedInUser(t, loginUser(t, "user2"), scopes...)
	token4 := getTokenForLoggedInUser(t, loginUser(t, "user4"), scopes...)
	call := func(token, method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		return MakeRequest(t, NewRequestWithJSON(t, method, "/api/v1"+path, body).AddTokenAuth(token), status)
	}
	refusal := func(resp *httptest.ResponseRecorder) string {
		t.Helper()
		return DecodeJSON(t, resp, &api.AgentError{}).Error
	}
	note := func(m *api.AgentMemory, name string) *api.AgentMemoryNote {
		t.Helper()
		for _, n := range m.Notes {
			if n.Note == name {
				return n
			}
		}
		require.Failf(t, "no note", name)
		return nil
	}

	// memory: each person's own; stale only when the same note changed
	var m api.AgentMemory
	DecodeJSON(t, call(token2, "GET", "/user/agents/memory", nil, http.StatusOK), &m)
	DecodeJSON(t, call(token2, "PUT", "/user/agents/memory/memory", api.AgentMemoryNoteOption{Text: "Deploys on Fridays.", Base: m.Head}, http.StatusOK), &m)
	h1 := m.Head
	DecodeJSON(t, call(token2, "PUT", "/user/agents/memory/user", api.AgentMemoryNoteOption{Text: "Uses pnpm.", Base: h1}, http.StatusOK), &m)
	assert.Equal(t, "Uses pnpm.\n", note(&m, "user").Text)
	userChange := note(&m, "user").Changes[0]
	assert.Equal(t, []string{"Uses pnpm."}, userChange.Added)
	call(token2, "PUT", "/user/agents/memory/memory", api.AgentMemoryNoteOption{Text: "Deploys on Mondays.", Base: h1}, http.StatusOK) // only another note changed since h1
	assert.Equal(t, "stale", refusal(call(token2, "PUT", "/user/agents/memory/user", api.AgentMemoryNoteOption{Text: "late", Base: h1}, http.StatusConflict)))
	DecodeJSON(t, call(token2, "POST", "/user/agents/memory/user/undo", api.AgentMemoryChangeOption{Commit: userChange.Commit}, http.StatusOK), &m)
	assert.Empty(t, note(&m, "user").Text)
	DecodeJSON(t, call(token2, "POST", "/user/agents/memory/user/restore", api.AgentMemoryChangeOption{Commit: userChange.Commit, Base: m.Head}, http.StatusOK), &m)
	assert.Equal(t, "Uses pnpm.\n", note(&m, "user").Text)
	call(token2, "PUT", "/user/agents/memory/repo", api.AgentMemoryNoteOption{Text: "x"}, http.StatusNotFound)
	DecodeJSON(t, call(token2, "GET", "/repos/user2/repo1/agents/memory", nil, http.StatusOK), &m)
	DecodeJSON(t, call(token2, "PUT", "/repos/user2/repo1/agents/memory", api.AgentMemoryNoteOption{Text: "Run make test first.", Base: m.Head}, http.StatusOK), &m)
	assert.Equal(t, "Run make test first.\n", note(&m, "repo").Text, "the note keeps its name for older clients")
	assert.Equal(t, "YOURS 2% — 20/1,000", note(&m, "repo").Gauge)
	assert.Equal(t, "invalid", refusal(call(token2, "PUT", "/repos/user2/repo1/agents/memory", api.AgentMemoryNoteOption{Text: strings.Repeat("x", 1001), Base: m.Head}, http.StatusUnprocessableEntity)), "a person's own note keeps to 1,000")
	var theirs api.AgentMemory
	DecodeJSON(t, call(token4, "GET", "/repos/user2/repo1/agents/memory", nil, http.StatusOK), &theirs)
	assert.Empty(t, note(&theirs, "repo").Text, "user4's own note of the repo")
	DecodeJSON(t, call(token4, "GET", "/user/agents/memory", nil, http.StatusOK), &theirs)
	assert.Empty(t, note(&theirs, "user").Text, "user4's own notes")

	// the repo's shared note: its writers change it, whoever reads the code reads it with who changed it
	var shared api.AgentMemory
	DecodeJSON(t, call(token2, "PUT", "/repos/user2/repo1/agents/memories", api.AgentMemoryNoteOption{Text: "Releases from main."}, http.StatusOK), &shared)
	assert.Equal(t, "Releases from main.\n", note(&shared, "repo").Text)
	assert.Equal(t, "REPO 0% — 19/5,000", note(&shared, "repo").Gauge)
	edit := note(&shared, "repo").Changes[0]
	assert.Equal(t, "user2", edit.Person)
	DecodeJSON(t, call(token4, "GET", "/repos/user2/repo1/agents/memories", nil, http.StatusOK), &theirs)
	assert.Equal(t, "Releases from main.\n", note(&theirs, "repo").Text, "a reader's too")
	DecodeJSON(t, call(token2, "GET", "/repos/user2/repo1/agents/memory", nil, http.StatusOK), &m)
	assert.Equal(t, "Run make test first.\n", note(&m, "repo").Text, "the owner's own note stays apart")
	assert.Equal(t, "not_found", refusal(call(token4, "PUT", "/repos/user2/repo1/agents/memories", api.AgentMemoryNoteOption{Text: "x", Base: shared.Head}, http.StatusNotFound)))
	assert.Equal(t, "not_found", refusal(call(token4, "POST", "/repos/user2/repo1/agents/memories/undo", api.AgentMemoryChangeOption{Commit: edit.Commit}, http.StatusNotFound)))
	assert.Equal(t, "stale", refusal(call(token2, "PUT", "/repos/user2/repo1/agents/memories", api.AgentMemoryNoteOption{Text: "late"}, http.StatusConflict)))
	DecodeJSON(t, call(token2, "POST", "/repos/user2/repo1/agents/memories/undo", api.AgentMemoryChangeOption{Commit: edit.Commit}, http.StatusOK), &shared)
	assert.Empty(t, note(&shared, "repo").Text)
	DecodeJSON(t, call(token2, "POST", "/repos/user2/repo1/agents/memories/restore", api.AgentMemoryChangeOption{Commit: edit.Commit, Base: shared.Head}, http.StatusOK), &shared)
	assert.Equal(t, "Releases from main.\n", note(&shared, "repo").Text)
	assert.Equal(t, "restore", note(&shared, "repo").Changes[0].Action)
	_, err := db.GetEngine(t.Context()).Where("repo_id = 1 AND type = ?", unit_model.TypeAgents).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	call(token4, "GET", "/repos/user2/repo1/agents/memories", nil, http.StatusOK)
	assert.Equal(t, "not_found", refusal(call(token2, "PUT", "/repos/user2/repo1/agents/memories", api.AgentMemoryNoteOption{Text: "x", Base: shared.Head}, http.StatusNotFound)), "the Agents unit is off")
	require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeAgents}))
	var gone api.Repository
	DecodeJSON(t, call(token2, "POST", "/user/repos", api.CreateRepoOption{Name: "memory-gone"}, http.StatusCreated), &gone)
	if !unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: gone.ID}).UnitEnabled(t.Context(), unit_model.TypeAgents) {
		require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: gone.ID, Type: unit_model.TypeAgents}))
	}
	call(token2, "PUT", "/repos/user2/memory-gone/agents/memories", api.AgentMemoryNoteOption{Text: "Short-lived."}, http.StatusOK)
	store := gitrepo.RepoLocalPath(memory.RepoStoreOf(gone.ID))
	require.DirExists(t, store)
	call(token2, "DELETE", "/repos/user2/memory-gone", nil, http.StatusNoContent)
	assert.NoDirExists(t, store, "the shared note goes with its repo")

	var review api.AgentMemoryReview
	DecodeJSON(t, call(token2, "GET", "/user/agents/memory/review", nil, http.StatusOK), &review)
	assert.True(t, review.On)
	codex := *review.Models["codex"]
	DecodeJSON(t, call(token2, "PUT", "/user/agents/memory/review", api.AgentMemoryReview{Models: map[string]*api.AgentMemoryReviewModel{"claude": {Model: "claude-haiku-5-5"}}}, http.StatusOK), &review)
	assert.False(t, review.On)
	assert.Equal(t, "claude-haiku-5-5", review.Models["claude"].Model)
	assert.Equal(t, codex, *review.Models["codex"], "an engine left out keeps its model")
	call(token2, "PUT", "/user/agents/memory/review", api.AgentMemoryReview{Models: map[string]*api.AgentMemoryReviewModel{"gemini": {Model: "x"}}}, http.StatusUnprocessableEntity)
	DecodeJSON(t, call(token4, "GET", "/user/agents/memory/review", nil, http.StatusOK), &review)
	assert.True(t, review.On, "user4's own setting")

	// per-repo defaults: what the body leaves out stays, and a row with nothing of its own goes
	var profiles []*api.AgentProfile
	DecodeJSON(t, call(token2, "GET", "/user/agents/profiles", nil, http.StatusOK), &profiles)
	require.NotEmpty(t, profiles)
	id, zero := profiles[0].ID, int64(0)
	var row api.AgentRepoDefault
	DecodeJSON(t, call(token2, "PUT", "/user/agents/repos/user2/repo1", api.AgentRepoDefaultOption{CodingAgent: &id}, http.StatusOK), &row)
	assert.Equal(t, api.AgentRepoDefault{RepoID: 1, Repository: "user2/repo1", CodingAgent: id}, row)
	DecodeJSON(t, call(token2, "PUT", "/user/agents/repos/user2/repo1", api.AgentRepoDefaultOption{ReviewersMode: "only", Reviewers: []int64{id}}, http.StatusOK), &row)
	assert.Equal(t, api.AgentRepoDefault{RepoID: 1, Repository: "user2/repo1", CodingAgent: id, Reviewers: []int64{id}}, row)
	var rows []*api.AgentRepoDefault
	DecodeJSON(t, call(token2, "GET", "/user/agents/repos", nil, http.StatusOK), &rows)
	assert.Equal(t, []*api.AgentRepoDefault{&row}, rows)
	call(token2, "PUT", "/user/agents/repos/user2/repo1", api.AgentRepoDefaultOption{CodingAgent: &zero, ReviewersMode: "yours"}, http.StatusNoContent)
	DecodeJSON(t, call(token2, "GET", "/user/agents/repos", nil, http.StatusOK), &rows)
	assert.Empty(t, rows)
	require.NoError(t, anorak_model.SaveAgentRepoDefault(t.Context(), &anorak_model.AgentRepoDefault{OwnerID: 2, RepoID: 1, CodingGone: "Old agent"}))
	DecodeJSON(t, call(token2, "PUT", "/user/agents/repos/user2/repo1", api.AgentRepoDefaultOption{ReviewersMode: "yours"}, http.StatusOK), &row)
	assert.Equal(t, "Old agent", row.CodingGone, "a warning stays until its field is set")
	call(token2, "DELETE", "/user/agents/repos/user2/repo1", nil, http.StatusNoContent)
	call(token2, "PUT", "/user/agents/repos/user2/repo2", api.AgentRepoDefaultOption{CodingAgent: &id}, http.StatusNotFound) // no Agents unit
	call(token2, "PUT", "/user/agents/repos/user2/nope", api.AgentRepoDefaultOption{CodingAgent: &id}, http.StatusNotFound)
	call(token2, "PUT", "/user/agents/repos/user2/repo1", api.AgentRepoDefaultOption{ReviewersMode: "all"}, http.StatusUnprocessableEntity)

	// a repo's workspace and upstream settings: its admins'
	var ws api.AgentRepoWorkspace
	DecodeJSON(t, call(token2, "PUT", "/repos/user2/repo1/agents/workspace", api.AgentRepoWorkspace{WorkspaceMode: "project"}, http.StatusOK), &ws)
	assert.Equal(t, "project", ws.WorkspaceMode)
	call(token2, "PUT", "/repos/user2/repo1/agents/workspace", api.AgentRepoWorkspace{WorkspaceMode: "shared"}, http.StatusUnprocessableEntity)
	call(token4, "GET", "/repos/user2/repo1/agents/workspace", nil, http.StatusForbidden)
	assert.Equal(t, "no_upstream", refusal(call(token2, "GET", "/repos/user2/repo1/agents/upstream", nil, http.StatusConflict)))
	_, err = db.GetEngine(t.Context()).ID(1).Cols("original_service_type", "original_url").Update(&repo_model.Repository{OriginalServiceType: api.GithubService, OriginalURL: "https://github.com/acme/app"})
	require.NoError(t, err)
	var up api.AgentRepoUpstream
	DecodeJSON(t, call(token2, "GET", "/repos/user2/repo1/agents/upstream", nil, http.StatusOK), &up)
	assert.Equal(t, api.AgentRepoUpstream{Upstream: "acme/app"}, up)
	call(token2, "PUT", "/repos/user2/repo1/agents/upstream", api.AgentRepoUpstreamOption{Token: "ghp_x", AppID: 1, AppKey: "k"}, http.StatusUnprocessableEntity)
	call(token4, "GET", "/repos/user2/repo1/agents/upstream", nil, http.StatusForbidden)
	call(token2, "DELETE", "/repos/user2/repo1/agents/upstream", nil, http.StatusNoContent)
}

// TestAPIAnorakPullReviewSettings: a repository's pull request review settings over the API, with the spec's refusals,
// a takeover in one request, and an agent's token that only switches reviews off.
func TestAPIAnorakPullReviewSettings(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.AgentInstance)))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, anorak_model.SetAgentInstance(t.Context(), 0, 2, anorak_model.AgentPolicyWriters))
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	_, err := anorak_service.SetAgentPermissions(t.Context(), user2, map[string]string{"repo_settings": "do"})
	require.NoError(t, err)
	agentToken := anorakAPITaskToken(t) // agents on in user2/repo1, and a task of user2's
	scopes := []auth_model.AccessTokenScope{auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository}
	token2 := getTokenForLoggedInUser(t, loginUser(t, "user2"), scopes...)
	token4 := getTokenForLoggedInUser(t, loginUser(t, "user4"), scopes...)
	token5 := getTokenForLoggedInUser(t, loginUser(t, "user5"), scopes...)
	const path = "/api/v1/repos/user2/repo1/agents/pull-reviews"
	put := func(token string, opt api.AgentRepoPullReviewsOption, status int) *api.AgentRepoPullReviews {
		t.Helper()
		return DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", path, opt).AddTokenAuth(token), status), &api.AgentRepoPullReviews{})
	}
	refused := func(token string, opt api.AgentRepoPullReviewsOption, status int) string {
		t.Helper()
		return DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", path, opt).AddTokenAuth(token), status), &api.AgentError{}).Error
	}
	reviewers := func(token string) (claude, codex int64) { // a reviewer on each engine, both in the person's Reviewers
		t.Helper()
		var ids []int64
		for _, engine := range []string{"claude", "codex"} {
			var p api.AgentProfile
			body := api.CreateAgentProfileOption{Name: "PR " + engine, Engine: engine}
			DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/agents/profiles", body).AddTokenAuth(token), http.StatusCreated), &p)
			ids = append(ids, p.ID)
		}
		MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/user/agents/lists", api.AgentLists{Coding: []int64{}, Reviewers: ids}).AddTokenAuth(token), http.StatusOK)
		return ids[0], ids[1]
	}
	runAs := func(s *api.AgentRepoPullReviews) string {
		if s.RunAs == nil {
			return ""
		}
		return s.RunAs.UserName
	}
	ids := func(s *api.AgentRepoPullReviews) []int64 {
		out := []int64{}
		for _, r := range s.Reviewers {
			out = append(out, r.ID)
		}
		return out
	}
	on, off, user2Name, user4Name, nobody := true, false, "user2", "user4", "nobody"

	switchedOff := test.MockVariableValue(&setting.AnorakAgents.PullReviews, false) // a server without the feature
	MakeRequest(t, NewRequest(t, "GET", path).AddTokenAuth(token2), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, "GET", path).AddTokenAuth(token5), http.StatusNotFound) // not an admin either
	put(token2, api.AgentRepoPullReviewsOption{Enabled: &off}, http.StatusNotFound)
	switchedOff()
	defer agent.MockPullReviewVersions("codex", nil)() // an engine that can't review pull requests yet
	c2, x2 := reviewers(token2)
	undo := agent.MockPullReviewVersions("claude", nil)
	put(token2, api.AgentRepoPullReviewsOption{Enabled: &on, Reviewers: &[]int64{c2}}, http.StatusUnprocessableEntity) // no engine reviews pull requests
	undo()

	// on by default, an existing repository's open pull request gets no review and no check until an admin turns reviews on
	var opened api.PullRequest
	DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/pulls/3").AddTokenAuth(token2), http.StatusOK), &opened)
	reviewStatus := func() []string {
		statuses, err := git_model.GetLatestCommitStatus(t.Context(), 1, opened.Head.Sha, db.ListOptionsAll)
		require.NoError(t, err)
		var out []string
		for _, st := range statuses {
			if st.Context == "anorak-review" {
				out = append(out, string(st.State)+" "+st.Description)
			}
		}
		return out
	}
	unittest.AssertNotExistsBean(t, &anorak_model.PullReview{PullID: opened.ID})
	assert.Empty(t, reviewStatus())

	s := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", path).AddTokenAuth(token2), http.StatusOK), &api.AgentRepoPullReviews{})
	assert.Equal(t, api.AgentRepoPullReviews{Reviewers: []*api.AgentPullReviewer{}, SkipDrafts: true, ReviewNewCommits: true}, *s, "a repository without a row reads as off")
	MakeRequest(t, NewRequest(t, "GET", path).AddTokenAuth(token5), http.StatusForbidden)
	// no reviewer, codex has no versions, a reviewer twice, someone else as Reviews run as
	for _, opt := range []api.AgentRepoPullReviewsOption{{Enabled: &on}, {Enabled: &on, Reviewers: &[]int64{x2}}, {Enabled: &on, Reviewers: &[]int64{c2, c2}}, {RunAs: &user4Name}} {
		assert.Equal(t, "invalid", refused(token2, opt, http.StatusUnprocessableEntity))
	}
	s = put(token2, api.AgentRepoPullReviewsOption{Enabled: &on, Reviewers: &[]int64{c2}, CountApproval: &on}, http.StatusOK)
	assert.True(t, s.Enabled && s.CountApproval)
	assert.Equal(t, "user2", runAs(s), "switching on with nobody picked saves the saver")
	assert.Equal(t, []int64{c2}, ids(s))
	assert.NotZero(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRepoSetting{RepoID: 1}).PullReviewsSince)
	assert.Equal(t, []string{"pending Not reviewed yet. Write /review to ask for a review."}, reviewStatus(), "opened before reviews were on")
	assert.Zero(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.PullReview{PullID: opened.ID}).TaskIndex, "no review starts by itself")
	assert.Equal(t, "invalid", refused(token2, api.AgentRepoPullReviewsOption{Reviewers: &[]int64{}}, http.StatusUnprocessableEntity), "the last reviewer while on")
	MakeRequest(t, NewRequestWithJSON(t, "PUT", path, api.AgentRepoPullReviewsOption{Enabled: &off}).AddTokenAuth(token5), http.StatusForbidden)

	// a second admin: switches off and changes options, never user2's picks, and takes over in one request
	MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/repos/user2/repo1/collaborators/user4", api.AddCollaboratorOption{Permission: new(api.RepoWritePermission("admin"))}).AddTokenAuth(token2), http.StatusNoContent)
	c4, _ := reviewers(token4)
	assert.Equal(t, "invalid", refused(token2, api.AgentRepoPullReviewsOption{Reviewers: &[]int64{c4}}, http.StatusUnprocessableEntity), "not user2's reviewer")
	for _, opt := range []api.AgentRepoPullReviewsOption{{Reviewers: &[]int64{c4}}, {CountApproval: &off}, {Enabled: &off, CountApproval: &off}} {
		assert.Equal(t, "not_yours", refused(token4, opt, http.StatusForbidden))
	}
	s = put(token4, api.AgentRepoPullReviewsOption{SkipDrafts: &off}, http.StatusOK)
	assert.False(t, s.SkipDrafts)
	assert.True(t, s.Enabled && s.CountApproval, "still on, with user2's approval")
	assert.Equal(t, []int64{c2}, ids(s))
	assert.Equal(t, "invalid", refused(token4, api.AgentRepoPullReviewsOption{RunAs: &user4Name}, http.StatusUnprocessableEntity), "a takeover while on brings reviewers")
	s = put(token4, api.AgentRepoPullReviewsOption{RunAs: &user4Name, Reviewers: &[]int64{c4}}, http.StatusOK)
	assert.True(t, s.Enabled, "taken over, still on")
	assert.False(t, s.CountApproval, "the approval was user2's")
	assert.Equal(t, "user4", runAs(s))
	assert.Equal(t, []int64{c4}, ids(s))
	s = put(token2, api.AgentRepoPullReviewsOption{Enabled: &off}, http.StatusOK)
	assert.False(t, s.Enabled)
	assert.Equal(t, "user4", runAs(s), "switching off keeps whose they were")
	assert.Equal(t, "invalid", refused(token2, api.AgentRepoPullReviewsOption{Enabled: &on}, http.StatusUnprocessableEntity), "switching on user4's reviews takes them over, with user2's reviewers")

	// an agent's token only switches reviews off
	for _, opt := range []api.AgentRepoPullReviewsOption{{Enabled: &on}, {RunAs: &user2Name}, {RunAs: &nobody}, {CountApproval: &off}} {
		assert.Equal(t, "refused", refused(agentToken, opt, http.StatusForbidden))
	}
	put(token4, api.AgentRepoPullReviewsOption{Enabled: &on}, http.StatusOK)
	for _, opt := range []api.AgentRepoPullReviewsOption{{SkipDrafts: &on}, {Enabled: &off, Reviewers: &[]int64{}}} {
		assert.Equal(t, "refused", refused(agentToken, opt, http.StatusForbidden))
	}
	s = put(agentToken, api.AgentRepoPullReviewsOption{Enabled: &off, SkipDrafts: &off, Reviewers: &[]int64{c4}}, http.StatusOK) // unchanged fields of user4's pass
	assert.False(t, s.Enabled)

	// a deleted agent leaves the ticked reviewers
	MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/user/agents/profiles/%d", c4)).AddTokenAuth(token4), http.StatusOK)
	s = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", path).AddTokenAuth(token2), http.StatusOK), &api.AgentRepoPullReviews{})
	assert.Empty(t, s.Reviewers)
	assert.Equal(t, []int64{}, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRepoSetting{RepoID: 1}).ReviewReviewers)
}
