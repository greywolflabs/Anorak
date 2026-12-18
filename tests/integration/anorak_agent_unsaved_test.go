// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAnorakAgentUnsaved: an agent writes the driver's unsaved changes as their Pipelines setting lets it, but saves,
// discards or undoes only on a card the driver allowed, whatever the setting: once, as shown, onto the production head
// shown; Never refuses even the card, and only the driver's own turn on their account gets them.
func TestAnorakAgentUnsaved(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentConnection), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
		_, asRunner := registerAnorakHost(t, "user2/repo1", 2)
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
		require.NoError(t, err)
		store := linkedPipelineRepo(t, user2, repo)
		token := getTokenForLoggedInUser(t, loginUser(t, "user2"), auth_model.AccessTokenScopeWriteRepository)
		const live = "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/"+store.FullName()+"/contents/pipelines/live.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(live))}).AddTokenAuth(token), http.StatusCreated)
		gitRepo, err := git.OpenRepository(ctx, store)
		require.NoError(t, err)
		defer gitRepo.Close()
		production := func() string {
			content, err := anorak_service.ReadPipelineSource(ctx, store, mustHead(t, gitRepo, store.DefaultBranch), "pipelines/live.yaml")
			require.NoError(t, err)
			return string(content)
		}

		created, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "c", Title: "CI", BaseBranch: "master", Engine: "claude", Text: "finish my change", Mode: agent.PhaseBuild})
		require.NoError(t, err)
		setPipelines := func(answer string) {
			_, err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where(builder.Eq{"repo_id": repo.ID}).Update(map[string]any{"permissions": `{"pipelines":"` + answer + `"}`})
			require.NoError(t, err)
		}
		setPipelines("do")
		lease := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "POST", agent.RunnerAPIPrefix+"/poll")), http.StatusOK), &agent.Lease{})
		require.True(t, lease.UnsavedChanges, "a build turn the person drives on their own account")
		base := fmt.Sprintf("%s/leases/%s", agent.RunnerAPIPrefix, lease.Attempt)
		gen := fmt.Sprintf("gen=%d", lease.Gen)
		call := func(method, path, id string, body any, status int, out any) {
			t.Helper()
			req := NewRequest(t, method, base+path+"?"+gen)
			if raw, ok := body.(json.Value); ok {
				req = NewRequestWithBody(t, method, base+path+"?"+gen, strings.NewReader(string(raw)))
			} else if body != nil {
				req = NewRequestWithJSON(t, method, base+path+"?"+gen, body)
			}
			if id != "" {
				req.Header.Set(agent.ApprovalHeader, id)
			}
			if resp := MakeRequest(t, asRunner(req), status); out != nil {
				require.NoError(t, json.Unmarshal(resp.Body.Bytes(), out))
			}
		}

		head := mustHead(t, gitRepo, store.DefaultBranch)
		blob, err := anorak_service.PipelineFileBlobID(ctx, store, head, "pipelines/live.yaml")
		require.NoError(t, err)
		const changed = live + "      - run: make lint\n"
		var row anorak_service.Unsaved
		call("POST", "/unsaved/file", "", map[string]any{"path": "pipelines/live.yaml", "version": 0, "base": head, "files": []any{
			map[string]any{"path": "pipelines/live.yaml", "op": "update", "content": changed, "blob": blob},
		}}, http.StatusOK, &row) // Do it: no card for a write that stays unsaved
		var list anorak_service.UnsavedList
		call("GET", "/unsaved", "", nil, http.StatusOK, &list)
		require.Len(t, list.Unsaved, 1)
		assert.Equal(t, live, production())

		rows := map[string]any{"rows": []any{map[string]any{"path": row.Path, "version": row.Version}}}
		call("POST", "/unsaved/save", "", rows, http.StatusForbidden, nil) // Do it still needs the card
		call("POST", "/unsaved/discard", "", map[string]any{"path": row.Path, "version": row.Version}, http.StatusForbidden, nil)
		call("POST", "/unsaved/undo", "", map[string]any{"repo": store.FullName(), "commit": head}, http.StatusForbidden, nil)
		assert.Equal(t, live, production())

		input, _ := json.Marshal(rows)
		allowed := func() (agent.ToolCard, string) {
			var card agent.ToolCard
			call("POST", "/cards", "", agent.ToolCardAsk{Tool: "save_unsaved_pipeline_changes", Input: input}, http.StatusOK, &card)
			id := uuid.Must(uuid.NewV7()).String()
			data, _ := json.Marshal(agent.ApprovalRequested{RequestID: id, CallID: "c-" + id, Tool: "save_unsaved_pipeline_changes", Summary: card.Summary, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Pin: card.Pin, Seal: card.Seal})
			batch := agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindApprovalRequested, Turn: lease.Turn, Data: data}}}
			MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/events", batch)), http.StatusOK)
			_, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, created.Index, anorak_service.AgentCommand{Op: anorak_service.OpAnswer, RequestID: id, Decision: agent.AllowOnce, IdempotencyKey: uuid.NewString()})
			require.NoError(t, err)
			return card, id
		}

		card, id := allowed()
		var shown map[string]any
		require.NoError(t, json.Unmarshal(card.Request.Body, &shown))
		shown["note"] = "something else"
		call(card.Request.Method, card.Request.Path, id, shown, http.StatusForbidden, nil) // not the call on the card
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/"+store.FullName()+"/contents/pipelines/other.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(live))}).AddTokenAuth(token), http.StatusCreated)
		call(card.Request.Method, card.Request.Path, id, card.Request.Body, http.StatusConflict, nil) // production moved since the card
		assert.Equal(t, live, production())

		card, id = allowed()
		assert.Contains(t, card.Summary, "Save to production in "+store.FullName())
		assert.Contains(t, card.Summary, "update pipelines/live.yaml")
		call(card.Request.Method, card.Request.Path, id, card.Request.Body, http.StatusOK, nil)
		assert.Equal(t, changed, production(), "the card's changes are live")
		call("GET", "/unsaved", "", nil, http.StatusOK, &list)
		assert.Empty(t, list.Unsaved)
		call(card.Request.Method, card.Request.Path, id, card.Request.Body, http.StatusForbidden, nil) // used up

		setPipelines("never")
		call("POST", "/cards", "", agent.ToolCardAsk{Tool: "save_unsaved_pipeline_changes", Input: input}, http.StatusForbidden, nil)
		call("POST", "/unsaved/file", "", map[string]any{"path": "pipelines/live.yaml", "version": 0, "base": mustHead(t, gitRepo, store.DefaultBranch), "files": []any{
			map[string]any{"path": "pipelines/live.yaml", "op": "update", "content": live, "blob": blob},
		}}, http.StatusForbidden, nil)

		for column, value := range map[string]int64{"driver_id": 1, "node_run_id": 1} { // someone else's turn, a node's run
			_, err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where(builder.Eq{"repo_id": repo.ID}).Update(map[string]any{column: value})
			require.NoError(t, err)
			call("GET", "/unsaved", "", nil, http.StatusForbidden, nil)
			_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where(builder.Eq{"repo_id": repo.ID}).Update(map[string]any{"driver_id": 2, "node_run_id": 0})
			require.NoError(t, err)
		}
	})
}

func mustHead(t *testing.T, gitRepo *git.Repository, branch string) string {
	t.Helper()
	id, err := gitRepo.GetBranchCommitID(t.Context(), branch)
	require.NoError(t, err)
	return id
}
