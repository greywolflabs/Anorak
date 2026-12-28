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
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakPullReviewAsk: Review again and the yes over the API and the page, with the spec's refusals, an
// Idempotency-Key bound to the action and the head, and a request the gate holds answered 202 with its state.
func TestAPIAnorakPullReviewAsk(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.AgentInstance)))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, anorak_model.SetAgentInstance(t.Context(), 0, 2, anorak_model.AgentPolicyWriters))
	enableAnorakAgents(t, 1)
	scopes := []auth_model.AccessTokenScope{auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository}
	token2 := getTokenForLoggedInUser(t, loginUser(t, "user2"), scopes...)
	token5 := getTokenForLoggedInUser(t, loginUser(t, "user5"), scopes...)
	const path = "/api/v1/repos/user2/repo1/pulls/3/agent-review"
	ask := func(token, key, action, head string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := NewRequestWithJSON(t, "POST", path, api.AgentPullReviewAskOption{Action: action, Head: head}).AddTokenAuth(token)
		if key != "" {
			req.SetHeader("Idempotency-Key", key)
		}
		return MakeRequest(t, req, status)
	}
	refused := func(token, key, action, head string, status int) string {
		t.Helper()
		return DecodeJSON(t, ask(token, key, action, head, status), &api.AgentError{}).Error
	}
	var pull api.PullRequest
	DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/pulls/3").AddTokenAuth(token2), http.StatusOK), &pull)
	head := pull.Head.Sha

	switchedOff := test.MockVariableValue(&setting.AnorakAgents.PullReviews, false) // a server without the feature
	ask(token2, "k0", "review", head, http.StatusNotFound)
	switchedOff()
	defer agent.MockPullReviewVersions("claude", []string{"2.5."})()
	var p api.AgentProfile
	DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/agents/profiles", api.CreateAgentProfileOption{Name: "PR", Engine: "claude"}).AddTokenAuth(token2), http.StatusCreated), &p)
	MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/user/agents/lists", api.AgentLists{Coding: []int64{}, Reviewers: []int64{p.ID}}).AddTokenAuth(token2), http.StatusOK)
	on := true
	MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/repos/user2/repo1/agents/pull-reviews", api.AgentRepoPullReviewsOption{Enabled: &on, Reviewers: &[]int64{p.ID}}).AddTokenAuth(token2), http.StatusOK)

	assert.Equal(t, "invalid", refused(token2, "", "review", head, http.StatusUnprocessableEntity))
	assert.Equal(t, "invalid", refused(token2, "k1", "fix", head, http.StatusUnprocessableEntity))
	assert.Equal(t, "invalid", refused(token2, "k1", "review", head[:7], http.StatusUnprocessableEntity))
	assert.Equal(t, "forbidden", refused(token5, "k1", "review", head, http.StatusForbidden), "a reader")
	assert.Equal(t, "forbidden", refused(token5, "k1", "yes", head, http.StatusForbidden))
	assert.Equal(t, "moved", refused(token2, "k1", "review", strings.Repeat("a", len(head)), http.StatusConflict))
	assert.Equal(t, "state", refused(token2, "k1", "yes", head, http.StatusConflict), "not from a fork")

	// the request waits, as no reviewer has a login on the host; the same key answers the same, bound to its request
	var first, replay api.AgentPullReviewAnswer
	DecodeJSON(t, ask(token2, "k1", "review", head, http.StatusAccepted), &first)
	assert.Equal(t, api.AgentPullReviewAnswer{State: "no_login", Queued: true}, first)
	DecodeJSON(t, ask(token2, "k1", "review", head, http.StatusAccepted), &replay)
	assert.Equal(t, first, replay)
	assert.Equal(t, "idempotency_key_reused", refused(token2, "k1", "yes", head, http.StatusConflict))

	// the page's twin: another click finds the review queued, and says so as a plain flash
	session := loginUser(t, "user2")
	resp := session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/pulls/3/agent-review", map[string]string{"action": "review", "head": head, "idempotency_key": "page1"}), http.StatusOK)
	assert.Equal(t, "/user2/repo1/pulls/3", test.RedirectURL(resp))
	assert.Equal(t, "A review is already queued", session.GetCookieFlashMessage().InfoMsg)
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/pulls/3/agent-review", map[string]string{"action": "review", "head": strings.Repeat("a", len(head)), "idempotency_key": "page2"}), http.StatusOK)
	assert.Equal(t, "New commits arrived. Look at them and click again.", session.GetCookieFlashMessage().ErrorMsg)
}
