// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type repoDefaultRow struct {
	RepoID        int64   `json:"repo_id"`
	Repository    string  `json:"repository"`
	CodingAgent   int64   `json:"coding_agent"`
	Reviewers     []int64 `json:"reviewers"`
	CodingGone    string  `json:"coding_gone"`
	ReviewersGone string  `json:"reviewers_gone"`
}

// TestAnorakRepoDefaults: the Repository defaults card finds only repos the person may start tasks in, saves their
// row and refuses one elsewhere naming it; the agent chip's tick sets the row's agent, which Home's start answer
// carries; a REST create without a pick runs as the row's agent with its reviewers; the delete dialog names the row,
// and deleting its last reviewer falls it back with a warning.
func TestAnorakRepoDefaults(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	connectAnorakEngine(t, 1, 2)
	user2 := loginUser(t, "user2")
	agentOf := func(ownerID int64, name string) int64 {
		p := &anorak_model.AgentProfile{Name: name, Engine: "claude"}
		require.NoError(t, anorak_service.CreateAgentProfile(ctx, ownerID, p))
		return p.ID
	}
	goAgent, sec := agentOf(2, "Go"), agentOf(2, "Sec")
	require.NoError(t, anorak_service.SetAgentLists(ctx, 2, &anorak_service.AgentLists{Coding: []int64{goAgent}, Reviewers: []int64{sec}}))
	page := func() (rows []repoDefaultRow) {
		t.Helper()
		doc := NewHTMLParser(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents"), http.StatusOK).Body)
		require.NoError(t, json.Unmarshal([]byte(doc.Find("#user-settings-agent-repos").AttrOr("data-rows", "")), &rows))
		return rows
	}
	search := func() (hits []map[string]any) {
		t.Helper()
		return DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents/repos/search?q="), http.StatusOK), hits)
	}
	assert.Empty(t, page())
	assert.Equal(t, []map[string]any{{"id": float64(1), "repository": "user2/repo1"}}, search(), "of user2's many repos, only repo1 runs agents")

	save := func(rows []map[string]any, status int) []repoDefaultRow {
		t.Helper()
		resp := user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/settings/agents/repos", map[string]any{"rows": rows, "removed": []int64{}}), status)
		if status != http.StatusOK {
			refusal := DecodeJSON(t, resp, api.AgentError{})
			assert.Equal(t, map[string]any{"repo": float64(2)}, refusal.Current, "the refusal names the repo")
			return nil
		}
		return DecodeJSON(t, resp, struct {
			Rows []repoDefaultRow `json:"rows"`
		}{}).Rows
	}
	save([]map[string]any{{"repo_id": 2, "coding_agent": goAgent}}, http.StatusUnprocessableEntity)
	rows := save([]map[string]any{{"repo_id": 1, "coding_agent": sec, "reviewers_mode": "only", "reviewers": []int64{sec}}}, http.StatusOK)
	assert.Equal(t, []repoDefaultRow{{RepoID: 1, Repository: "user2/repo1", CodingAgent: sec, Reviewers: []int64{sec}}}, rows)
	assert.Equal(t, rows, page(), "the page shows what the save answered")
	assert.Empty(t, search(), "a repo with a row isn't offered again")

	tick := func(session *TestSession, agentID int64, status int) map[string]int64 {
		t.Helper()
		resp := session.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/repo1/agents/default", map[string]int64{"agent": agentID}), status)
		if status != http.StatusOK {
			return nil
		}
		return DecodeJSON(t, resp, map[string]int64{})
	}
	assert.Equal(t, map[string]int64{"default_agent": goAgent}, tick(user2, goAgent, http.StatusOK))
	tick(user2, agentOf(4, "Theirs"), http.StatusUnprocessableEntity)
	tick(loginUser(t, "user4"), goAgent, http.StatusNotFound) // reads repo1, can't start tasks there
	var answer shared_anorak.StartAnswer
	DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/start"), http.StatusOK), &answer)
	assert.Equal(t, []any{"user2/repo1", goAgent}, []any{answer.Repo, answer.DefaultAgent})

	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	req := NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/agents/tasks", api.CreateAgentTaskOption{Title: "No pick", BaseBranch: "master", Text: "plan it"}).AddTokenAuth(token)
	req.SetHeader("Idempotency-Key", "repo-defaults")
	created := DecodeJSON(t, MakeRequest(t, req, http.StatusCreated), &api.AgentCommandResult{})
	task, has, err := anorak_model.GetAgentTask(ctx, 1, created.Index)
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, goAgent, task.Agent.ID, "the row's agent")
	if assert.Len(t, task.Reviewers, 1) {
		assert.Equal(t, sec, task.Reviewers[0].ID, "the row's reviewers")
	}

	uses := DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user/settings/agents/profiles/%d/uses", sec)), http.StatusOK), struct {
		Uses struct {
			Repos []map[string]any `json:"repos"`
		} `json:"uses"`
	}{})
	assert.Equal(t, []map[string]any{{"repository": "user2/repo1", "coding": false, "reviewer": true, "reviewers_left": []any{}}}, uses.Uses.Repos)
	user2.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/user/settings/agents/profiles/%d/delete", sec)), http.StatusOK)
	assert.Equal(t, []repoDefaultRow{{RepoID: 1, Repository: "user2/repo1", CodingAgent: goAgent, ReviewersGone: "Sec"}}, page())
}
