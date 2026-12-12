// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/git/gitrepo"
	api "gitea.dev/modules/structs"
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
