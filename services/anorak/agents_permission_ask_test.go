// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAgentPermissionAsk: the check answers a card only for an Ask me write of a build turn, in words with what it
// touches; the approved call makes the request once, only after the driver allowed that card, and refuses when what the
// card showed changed.
func TestAgentPermissionAsk(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f) // maps user2, with Claude connected
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	check := func(method, path, body string) (*agent.PermissionCheck, error) {
		return AgentLeaseCheckPermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, agent.PermissionAskInput{Method: method, Path: path, Body: json.Value(body), Reason: "you asked me to"})
	}
	_, err = check("DELETE", "/api/v1/repos/user2/repo1", "")
	assertAgentErr(t, err, "refused") // a planning turn puts it in its plan
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)

	card := func(method, path, body string) agent.PermissionCard {
		t.Helper()
		c, err := check(method, path, body)
		require.NoError(t, err)
		require.True(t, agent.ValidPermissionPin(c.Pin))
		assert.Equal(t, agent.PermissionPin(c.Expect), c.Pin)
		return c.Card
	}
	del := card("DELETE", "/api/v1/repos/user2/repo1", "")
	assert.Equal(t, "Delete repository user2/repo1", del.Sentence)
	assert.Equal(t, []string{agent.GroupDelete, agent.UndoNo, "you asked me to"}, []string{del.Group, del.Undo, del.Reason})
	require.GreaterOrEqual(t, len(del.Touches), 3)
	assert.Equal(t, "Repository user2/repo1 (public)", del.Touches[0])
	assert.Contains(t, del.Touches[1], "Default branch master at ")
	assert.Contains(t, del.Touches[2], "open issues")

	assert.Equal(t, `Give user4 "write" access to user2/repo1`, card("PUT", "/repos/user2/repo1/collaborators/user4", `{"permission": "write"}`).Sentence, "a path without /api/v1 is under it")
	assert.Equal(t, `Change user2/repo1: default branch "main", make it private`, card("PATCH", "/api/v1/repos/user2/repo1", `{"private": true, "default_branch": "main"}`).Sentence)
	archive := card("PATCH", "/api/v1/repos/user2/repo1", `{"archived": true}`)
	assert.Equal(t, []string{"Archive user2/repo1 (read-only, its agents stop)", agent.GroupDelete}, []string{archive.Sentence, archive.Group})
	secret := card("PUT", "/api/v1/repos/user2/repo1/actions/secrets/TOKEN", `{"data": "s3cret"}`)
	assert.Equal(t, "Set secret TOKEN in user2/repo1", secret.Sentence)
	assert.JSONEq(t, `{"data": "[hidden: 6 characters]"}`, string(secret.Request.Body), "a card never shows a secret's value")
	assert.Equal(t, "/api/v1/repos/user2/repo1/actions/secrets/TOKEN?access_token=%5Bhidden%3A+3+characters%5D&x=1", card("PUT", "/api/v1/repos/user2/repo1/actions/secrets/TOKEN?access_token=abc&x=1", `{"data": "s"}`).Request.Path, "nor one in the query")
	unknown := card("POST", "/api/v1/repos/user2/repo1/frobnicate", `{"x": 1}`)
	assert.Equal(t, []any{"Make a request Anorak has no words for: POST /api/v1/repos/user2/repo1/frobnicate", false, agent.UndoUnknown}, []any{unknown.Sentence, unknown.Known, unknown.Undo})

	for _, c := range []struct{ method, path, body, code string }{
		{"POST", "/api/v1/repos/user2/repo1/issues", `{"title": "x"}`, "invalid"}, // Do it
		{"POST", "/api/v1/user/keys", `{}`, "refused"},                            // the never-list
		{"DELETE", "/api/v1/repos/user2/nope", "", "invalid"},
		{"DELETE", "/api/v1/repos/user2/repo1/../repo2", "", "invalid"},
		{"GET", "/api/v1/repos/user2/repo1", "", "invalid"},
	} {
		_, err := check(c.method, c.path, c.body)
		assertAgentErr(t, err, c.code)
	}
	task := f.task(index)
	task.Permissions = agent.Permissions{agent.GroupEveryday: agent.PermissionAsk, agent.GroupDelete: agent.PermissionNever}
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
	require.NoError(t, err)
	_, err = check("DELETE", "/api/v1/repos/user2/repo1", "")
	assertAgentErr(t, err, "refused")
	_, err = check("POST", "/api/v1/repos/user2/repo1/issues/1/assets", "")
	var ae *AgentError
	require.ErrorAs(t, err, &ae)
	assert.Contains(t, ae.Msg, "a file upload can't go through a card")
	task.Permissions = nil
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
	require.NoError(t, err)

	// the approved call
	var made []string
	t.Cleanup(test.MockVariableValue(&apiDispatcher, http.Handler(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		made = append(made, req.Method+" "+req.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))))
	ask := agent.PermissionAskInput{Method: "PUT", Path: "/api/v1/repos/user2/repo1/topics/agents", Reason: "tidy"}
	c, err := AgentLeaseCheckPermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, ask)
	require.NoError(t, err)
	requestID := newAgentID()
	call := agent.PermissionCall{PermissionAskInput: ask, RequestID: requestID, Expect: c.Expect}
	_, err = AgentLeasePermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, call)
	assertAgentErr(t, err, "refused") // no card was asked about
	_, err = IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{
		runnerEvent(agent.KindApprovalRequested, lease.Turn, agent.ApprovalRequested{RequestID: requestID, CallID: "c1", Tool: agent.ToolAskPermission, Summary: c.Card.Sentence, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Permission: &c.Card, PermissionPin: c.Pin, Seal: c.Seal}),
	}})
	require.NoError(t, err)
	_, err = AgentLeasePermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, call)
	assertAgentErr(t, err, "refused") // asked, not answered
	f.must(index, AgentCommand{Op: OpAnswer, RequestID: requestID, Decision: agent.AllowOnce})
	res, err := AgentLeasePermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, call)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, res.Status)
	res, err = AgentLeasePermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, call)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, res.Status, "a repeat answers what the first call got")
	assert.Equal(t, []string{"PUT /api/v1/repos/user2/repo1/topics/agents"}, made, "made once")

	// what the card showed changed: a delete card pins the open issue count
	ask = agent.PermissionAskInput{Method: "DELETE", Path: "/api/v1/repos/user2/repo1", Reason: "gone"}
	c, err = AgentLeaseCheckPermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, ask)
	require.NoError(t, err)
	requestID = newAgentID()
	_, err = IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{
		runnerEvent(agent.KindApprovalRequested, lease.Turn, agent.ApprovalRequested{RequestID: requestID, CallID: "c2", Tool: agent.ToolAskPermission, Summary: c.Card.Sentence, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Permission: &c.Card, PermissionPin: c.Pin, Seal: c.Seal}),
	}})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpAnswer, RequestID: requestID, Decision: agent.AllowOnce})
	_, err = db.GetEngine(f.ctx).ID(f.repo.ID).Incr("num_issues").Update(new(repo_model.Repository))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.GetEngine(context.Background()).ID(f.repo.ID).Decr("num_issues").Update(new(repo_model.Repository))
	})
	_, err = AgentLeasePermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, agent.PermissionCall{PermissionAskInput: ask, RequestID: requestID, Expect: c.Expect})
	assertAgentErr(t, err, "conflict")
	assert.Len(t, made, 1, "nothing was deleted")
}

// TestAgentPermissionAskClaim: a claim still running answers in_progress, and once its server has been gone long
// enough, unknown, never running the request again.
func TestAgentPermissionAskClaim(t *testing.T) {
	f := newAgentsFixture(t)
	a := &anorak_model.AgentPermissionAsk{RequestID: newAgentID(), TaskID: 1, Attempt: "a1"}
	claim, claimed, err := anorak_model.ClaimAgentPermissionAsk(f.ctx, a)
	require.NoError(t, err)
	require.True(t, claimed)
	_, claimed, err = anorak_model.ClaimAgentPermissionAsk(f.ctx, &anorak_model.AgentPermissionAsk{RequestID: a.RequestID, TaskID: 1, Attempt: "a1"})
	require.NoError(t, err)
	assert.False(t, claimed)
	_, err = askAnswer(f.ctx, claim, "a1")
	assertAgentErr(t, err, "in_progress")
	_, err = askAnswer(f.ctx, claim, "a2")
	assertAgentErr(t, err, "refused")
	t.Cleanup(test.MockVariableValue(&askStaleAfter, -time.Second))
	_, err = askAnswer(f.ctx, claim, "a1")
	assertAgentErr(t, err, "unknown")
	stored, err := anorak_model.GetAgentPermissionAsk(f.ctx, a.RequestID)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.PermissionAskUnknown, stored.State)
}

// TestApprovedAsk: an allowed card lets through only the request it names, once.
func TestApprovedAsk(t *testing.T) {
	r := &askRequest{Method: "DELETE", Path: "/api/v1/repos/a/b", Body: json.Value(`{"x":1}`)}
	ctx := context.WithValue(t.Context(), approvedAskKey{}, &approvedAsk{attempt: "at", method: r.Method, path: r.Path, group: agent.GroupDelete, body: r.bodyDigest()})
	req := func(body string) *http.Request {
		return httptest.NewRequestWithContext(ctx, "DELETE", "/api/v1/repos/a/b", strings.NewReader(body))
	}
	assert.False(t, approvedAskFor(req(`{"x":2}`), "at", agent.GroupDelete), "another body")
	assert.False(t, approvedAskFor(req(`{"x":1}`), "other", agent.GroupDelete), "another attempt")
	assert.False(t, approvedAskFor(req(`{"x":1}`), "at", agent.GroupAccess), "another group")
	ok := req(`{"x":1}`)
	assert.True(t, approvedAskFor(ok, "at", agent.GroupDelete))
	body, _ := io.ReadAll(ok.Body)
	assert.JSONEq(t, `{"x":1}`, string(body), "the handler still reads the body")
	assert.False(t, approvedAskFor(req(`{"x":1}`), "at", agent.GroupDelete), "used up")
}

// TestGroupRefusalMasks: an Ask me refusal names the request without a secret from its query.
func TestGroupRefusalMasks(t *testing.T) {
	err := groupRefusal(&apiWrite{group: agent.GroupDelete, answer: agent.PermissionAsk}, httptest.NewRequest(http.MethodDelete, "/api/v1/repos/a/b?access_token=abc", nil))
	var ae *AgentError
	require.ErrorAs(t, err, &ae)
	assert.Contains(t, ae.Msg, "Send the same request with ask_permission: DELETE /api/v1/repos/a/b?access_token=%5Bhidden")
	assert.NotContains(t, ae.Msg, "abc")
}
