// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	api "gitea.dev/modules/structs"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakTaskActions: the task page's pin, attachments and upstream preview over the API, with the web's checks.
func TestAPIAnorakTaskActions(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	connectAnorakEngine(t, 1, 2)
	user2, user4 := loginUser(t, "user2"), loginUser(t, "user4")
	token2 := getTokenForLoggedInUser(t, user2, auth_model.AccessTokenScopeWriteRepository)
	token4 := getTokenForLoggedInUser(t, user4, auth_model.AccessTokenScopeWriteRepository)
	call := func(token, method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := NewRequestWithJSON(t, method, "/api/v1/repos/user2/repo1/agents"+path, body).AddTokenAuth(token)
		return MakeRequest(t, req.SetHeader("Idempotency-Key", path+method), status)
	}
	upload := func(token, path, name string, status int) string {
		t.Helper()
		body := &bytes.Buffer{}
		w := multipart.NewWriter(body)
		part, err := w.CreateFormFile("attachment", name)
		require.NoError(t, err)
		_, _ = part.Write([]byte("file " + name))
		require.NoError(t, w.Close())
		req := NewRequestWithBody(t, "POST", "/api/v1/repos/user2/repo1/agents"+path, body).AddTokenAuth(token)
		req.Header.Set("Content-Type", w.FormDataContentType())
		resp := MakeRequest(t, req, status)
		if status != http.StatusCreated {
			return ""
		}
		return DecodeJSON(t, resp, &api.AgentAttachment{}).UUID
	}

	first := upload(token2, "/attachments", "mockup.png", http.StatusCreated)
	upload(token4, "/attachments", "x.png", http.StatusForbidden) // can't run its agents
	call(token4, "DELETE", "/attachments/"+first, nil, http.StatusNotFound)
	call(token2, "DELETE", "/attachments/"+first, nil, http.StatusNoContent)

	var created api.AgentCommandResult
	DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/agents/tasks", api.CreateAgentTaskOption{Title: "Logo", BaseBranch: "master", Engine: "claude", Text: "plan it"}).AddTokenAuth(token2).SetHeader("Idempotency-Key", "create"), http.StatusCreated), &created)
	task := fmt.Sprintf("/tasks/%d", created.Index)
	call(token2, "POST", task+"/stop", nil, http.StatusOK)

	logo := upload(token2, task+"/attachments", "logo.png", http.StatusCreated)
	upload(token4, task+"/attachments", "x.png", http.StatusForbidden) // not the driver
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/agents"+task+"/attachments/"+logo), http.StatusNotFound)
	var got api.AgentTask
	DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/agents"+task).AddTokenAuth(token2), http.StatusOK), &got)
	call(token2, "POST", task+"/messages", api.AgentMessageOption{Text: "make it blue", Mode: "plan", AfterSeq: got.HeadSeq, Attachments: []string{logo}}, http.StatusOK)
	assert.Equal(t, "file logo.png", MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/agents"+task+"/attachments/"+logo), http.StatusOK).Body.String(), "for the task's readers")
	call(token2, "DELETE", "/attachments/"+logo, nil, http.StatusNotFound) // sent, so the task's

	assert.False(t, got.Pinned)
	assert.True(t, DecodeJSON(t, call(token4, "POST", task+"/pin", nil, http.StatusOK), &api.AgentTaskPin{}).Pinned, "anyone who reads the task, for themselves")
	var list []*api.AgentTask
	DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/agents/tasks").AddTokenAuth(token4), http.StatusOK), &list)
	require.Len(t, list, 1)
	assert.True(t, list[0].Pinned)
	DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/agents"+task).AddTokenAuth(token2), http.StatusOK), &got)
	assert.False(t, got.Pinned, "pins are each person's own")
	call(token4, "POST", task+"/unpin", nil, http.StatusOK)
	DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/agents"+task).AddTokenAuth(token4), http.StatusOK), &got)
	assert.False(t, got.Pinned)
	MakeRequest(t, NewRequest(t, "POST", "/api/v1/repos/user2/repo1/agents"+task+"/pin"), http.StatusUnauthorized)

	var refusal api.AgentError
	DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/agents"+task+"/upstream").AddTokenAuth(token2), http.StatusConflict), &refusal)
	assert.Equal(t, "no_upstream", refusal.Error)
	_, err := db.GetEngine(t.Context()).ID(1).Cols("original_service_type", "original_url").Update(&repo_model.Repository{OriginalServiceType: api.GithubService, OriginalURL: "https://github.com/acme/app"})
	require.NoError(t, err)
	var preview api.AgentUpstreamPreview
	DecodeJSON(t, call(token4, "GET", task+"/upstream", nil, http.StatusOK), &preview)
	assert.Equal(t, api.AgentUpstreamPreview{Upstream: "acme/app", BaseBranch: "master", HeadBranch: preview.HeadBranch, Commits: []api.AgentUpstreamCommit{}}, preview, "a reader sees where it goes, not what holds it back")
	DecodeJSON(t, call(token4, "POST", task+"/upstream", api.AgentSendUpstreamOption{HeadSHA: "x"}, http.StatusForbidden), &refusal)
	assert.Equal(t, "forbidden", refusal.Error, "only the driver or a repo admin sends")
	DecodeJSON(t, call(token2, "POST", task+"/upstream", api.AgentSendUpstreamOption{HeadSHA: "x"}, http.StatusConflict), &refusal)
	assert.Equal(t, "no_sign_in", refusal.Error, "refused before anything reaches GitHub")
}
