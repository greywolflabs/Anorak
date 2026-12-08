// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAPIAnorakPermissionAsk: an Ask me write names itself in its refusal, and the request its card allowed goes
// through the API's own router once, as the driver, while the same request sent directly stays refused.
func TestAPIAnorakPermissionAsk(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	enableAnorakAgents(t, repo.ID)
	conn := connectAnorakEngine(t, repo.ID, user2.ID)
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
	require.NoError(t, err)
	created, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{
		Op: anorak_service.OpCreate, Title: "Topics", BaseBranch: "master", Engine: "claude", Text: "tag it", IdempotencyKey: uuid.NewString(),
	})
	require.NoError(t, err)
	attempt, gen, _, err := anorak_service.GrantLease(ctx, repo, created.Index, conn.RunnerID, conn.ID)
	require.NoError(t, err)
	got, has, err := anorak_model.GetAgentAttempt(ctx, attempt)
	require.NoError(t, err)
	require.True(t, has)
	_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": got.TurnID}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)
	runner := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: conn.RunnerID})
	token := anorak_model.AgentPushToken(attempt)

	const path = "/api/v1/repos/user2/repo1/topics/agents"
	type refusal struct{ Message, Error, Group string }
	r := DecodeJSON(t, MakeRequest(t, NewRequest(t, "PUT", path).AddTokenAuth(token), http.StatusForbidden), &refusal{})
	assert.Equal(t, []string{"needs_approval", agent.GroupRepoSettings}, []string{r.Error, r.Group})
	assert.Equal(t, `needs your OK: "Repository settings" is set to Ask me. Send the same request with ask_permission: PUT `+path+".", r.Message)

	ask := agent.PermissionAskInput{Method: "PUT", Path: path, Reason: "you asked for a topic"}
	check, err := anorak_service.AgentLeaseCheckPermissionAsk(ctx, runner, attempt, gen, ask)
	require.NoError(t, err)
	assert.Equal(t, "Add topic agents to user2/repo1", check.Card.Sentence)
	requestID := uuid.Must(uuid.NewV7()).String()
	data, _ := json.Marshal(agent.ApprovalRequested{RequestID: requestID, CallID: "c1", Tool: agent.ToolAskPermission, Summary: check.Card.Sentence, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Permission: &check.Card, PermissionPin: check.Pin, Seal: check.Seal})
	_, err = anorak_service.IngestAgentLease(ctx, runner, attempt, &agent.EventBatch{Gen: gen, Events: []agent.RunnerEvent{{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindApprovalRequested, Turn: got.TurnID, Data: data}}})
	require.NoError(t, err)
	_, err = anorak_service.RunAgentCommand(ctx, user2, perm, repo, created.Index, anorak_service.AgentCommand{Op: anorak_service.OpAnswer, RequestID: requestID, Decision: agent.AllowOnce, IdempotencyKey: uuid.NewString()})
	require.NoError(t, err)

	res, err := anorak_service.AgentLeasePermissionAsk(ctx, runner, attempt, gen, agent.PermissionCall{PermissionAskInput: ask, RequestID: requestID, Expect: check.Expect})
	require.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, res.Status)
	assert.Contains(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repo.ID}).Topics, "agents", "made as the driver")
	MakeRequest(t, NewRequest(t, "DELETE", path).AddTokenAuth(token), http.StatusForbidden) // the card covered only its own request
	MakeRequest(t, NewRequest(t, "PUT", "/api/v1/repos/user2/repo1/topics/other").AddTokenAuth(token), http.StatusForbidden)
}
