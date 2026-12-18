// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	repo_module "gitea.dev/modules/repository"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIAnorakPipelines(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	codeRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
	ciRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})   // user2/repo2
	require.NoError(t, anorak_model.MarkPipelineRepo(ctx, ciRepo))
	_, err := repo_module.SyncRepoBranches(ctx, ciRepo.ID, user2.ID)
	require.NoError(t, err)
	testCreateFileInBranch(t, user2, ciRepo, createFileInBranchOptions{OldBranch: "master"}, map[string]string{"build.yaml": "on: workflow_dispatch\njobs:\n  job:\n    runs-on: x\n    steps:\n      - run: echo\n"})
	trigger, err := anorak_service.CreateTrigger(ctx, codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
		Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "master", Pipelines: "build.yaml",
		Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}}, Enabled: true,
	})
	require.NoError(t, err)

	pipelines := "/api/v1/repos/user2/repo1/pipelines"
	pipeURL := fmt.Sprintf("%s/%d", pipelines, trigger.ID)
	admin := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	read := func(token string) *api.Pipeline {
		return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pipeURL).AddTokenAuth(token), http.StatusOK), &api.Pipeline{})
	}
	type write struct {
		method, path string
		body         any
	}
	writes := []write{
		{"POST", "/triggers", map[string]any{"type": "push", "settings": map[string]any{"branches": []string{"main"}}}},
		{"PATCH", "/triggers/workflow_dispatch", map[string]any{"branches": []string{"main"}}},
		{"DELETE", "/triggers/workflow_dispatch", nil},
		{"PATCH", "", map[string]any{"name": "renamed"}},
		{"DELETE", "", nil},
	}
	assertUnchanged := func(t *testing.T, version int64) {
		stored := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: trigger.ID})
		assert.Equal(t, version, stored.Version)
		assert.Len(t, stored.Events, 1)
	}

	t.Run("Admin", func(t *testing.T) {
		list := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pipelines).AddTokenAuth(admin), http.StatusOK), &api.PipelineList{})
		require.Len(t, list.Pipelines, 1)
		assert.Equal(t, "build", list.Pipelines[0].Name)
		assert.Equal(t, "user2/repo2", *list.Pipelines[0].Source.Repo)

		added := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", pipeURL+"/triggers", map[string]any{
			"type": "push", "settings": map[string]any{"branches": []string{"release/*"}},
		}).AddTokenAuth(admin), http.StatusOK), &api.Pipeline{})
		assert.Equal(t, []api.PipelineTrigger{{ID: "push", Type: "push", Branches: []string{"release/*"}}, {ID: "workflow_dispatch", Type: "workflow_dispatch"}}, added.Triggers)
		p := read(admin)
		assert.Equal(t, added.Triggers, p.Triggers)
		assert.True(t, p.CanEdit)
		require.NotEmpty(t, p.History)
		assert.Equal(t, api.PipelineChange{Action: "update", At: p.History[0].At, Doer: "user2", Fields: []string{"events"}}, p.History[0], "no agent task")

		changed := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("%s/triggers/push?version=%d", pipeURL, p.Version), map[string]any{
			"branches": []string{"release/*", "main"},
		}).AddTokenAuth(admin), http.StatusOK), &api.Pipeline{})
		assert.Equal(t, []string{"release/*", "main"}, changed.Triggers[0].Branches)
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", pipeURL+"/triggers/push", map[string]any{"branches": []string{}}).AddTokenAuth(admin), http.StatusUnprocessableEntity)

		removed := DecodeJSON(t, MakeRequest(t, NewRequest(t, "DELETE", pipeURL+"/triggers/push").AddTokenAuth(admin), http.StatusOK), &api.Pipeline{})
		assert.Equal(t, []api.PipelineTrigger{{ID: "workflow_dispatch", Type: "workflow_dispatch"}}, removed.Triggers)

		resp := MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("%s/triggers/workflow_dispatch?version=%d", pipeURL, p.Version)).AddTokenAuth(admin), http.StatusConflict)
		assert.Equal(t, "conflict", DecodeJSON(t, resp, &api.AgentError{}).Error, "a stale version changes nothing")
		assertUnchanged(t, removed.Version)

		renamed := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("%s?version=%d", pipeURL, removed.Version), map[string]any{
			"name": "build2", "enabled": false,
		}).AddTokenAuth(admin), http.StatusOK), &api.Pipeline{})
		assert.Equal(t, "build2", renamed.Name)
		assert.False(t, renamed.Enabled)
		resp = MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("%s?version=%d", pipeURL, removed.Version), map[string]any{"name": "build3"}).AddTokenAuth(admin), http.StatusConflict)
		assert.Equal(t, "conflict", DecodeJSON(t, resp, &api.AgentError{}).Error)
		assert.True(t, DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PATCH", pipeURL, map[string]any{"enabled": true}).AddTokenAuth(admin), http.StatusOK), &api.Pipeline{}).Enabled)
		resp = MakeRequest(t, NewRequestWithJSON(t, "PATCH", pipeURL, map[string]any{"source": map[string]any{"pipelines": "build.yaml lint.yaml"}}).AddTokenAuth(admin), http.StatusUnprocessableEntity)
		assert.Contains(t, resp.Body.String(), "a trigger runs one pipeline file")
		assertUnchanged(t, renamed.Version)

		newPipeline := func(name string, extra map[string]any) map[string]any {
			body := map[string]any{"name": name, "source": map[string]any{"repo": "user2/repo2", "pipelines": "build.yaml"}}
			maps.Copy(body, extra)
			return body
		}
		created := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", pipelines, newPipeline("copied", nil)).AddTokenAuth(admin), http.StatusCreated), &api.Pipeline{})
		assert.Equal(t, []api.PipelineTrigger{{ID: "workflow_dispatch", Type: "workflow_dispatch"}}, created.Triggers, "copied from the file's on:")
		require.NotEmpty(t, created.History)
		assert.Equal(t, api.PipelineChange{Action: "create", At: created.History[0].At, Doer: "user2", Fields: created.History[0].Fields}, created.History[0], "no agent task")
		MakeRequest(t, NewRequestWithJSON(t, "POST", pipelines, newPipeline("copied", nil)).AddTokenAuth(admin), http.StatusUnprocessableEntity)
		resp = MakeRequest(t, NewRequestWithJSON(t, "POST", pipelines, newPipeline("nulled", map[string]any{"triggers": nil})).AddTokenAuth(admin), http.StatusUnprocessableEntity)
		assert.Contains(t, DecodeJSON(t, resp, &api.AgentError{}).Message, "can't be null")

		createdURL := fmt.Sprintf("%s/%d", pipelines, created.ID)
		resp = MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("%s?version=%d", createdURL, created.Version+1)).AddTokenAuth(admin), http.StatusConflict)
		assert.Equal(t, "conflict", DecodeJSON(t, resp, &api.AgentError{}).Error, "a stale version deletes nothing")
		unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: created.ID})
		MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("%s?version=%d", createdURL, created.Version)).AddTokenAuth(admin), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "GET", createdURL).AddTokenAuth(admin), http.StatusNotFound)
	})

	t.Run("CodeWriter", func(t *testing.T) {
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, codeRepo, user4, perm_model.AccessModeWrite))
		token := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
		version := read(token).Version
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", pipelines, map[string]any{"name": "mine", "source": map[string]any{"pipelines": "build.yaml"}}).AddTokenAuth(token), http.StatusForbidden)
		assert.Contains(t, DecodeJSON(t, resp, &api.AgentError{}).Message, "needs a repository admin")
		for _, w := range writes {
			resp := MakeRequest(t, NewRequestWithJSON(t, w.method, pipeURL+w.path, w.body).AddTokenAuth(token), http.StatusForbidden)
			assert.Contains(t, DecodeJSON(t, resp, &api.AgentError{}).Message, "needs a repository admin", w.method)
		}
		assertUnchanged(t, version)

		preview := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", pipeURL+"/run-preview").AddTokenAuth(token), http.StatusOK), &api.PipelineRunPreview{})
		assert.Equal(t, "refs/heads/master", preview.Ref, "the default branch")
		assert.Len(t, preview.SHA, 40)
		assert.Len(t, preview.CISHA, 40)
		resp = MakeRequest(t, NewRequestWithJSON(t, "POST", pipeURL+"/runs", map[string]any{"expected_sha": "0000000000000000000000000000000000000000"}).AddTokenAuth(token), http.StatusConflict)
		assert.Equal(t, "conflict", DecodeJSON(t, resp, &api.AgentError{}).Error)
		started := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", pipeURL+"/runs", map[string]any{
			"ref": "master", "expected_sha": preview.SHA, "expected_ci_sha": preview.CISHA, "expected_version": preview.Version,
		}).AddTokenAuth(token), http.StatusCreated), &api.PipelineRunStarted{})
		assert.Equal(t, preview.SHA, started.SHA)
		assert.False(t, started.Debug)
		last := read(admin).History[0]
		assert.Equal(t, api.PipelineChange{Action: "run", At: last.At, Doer: "user4", RunID: started.RunID, Fields: []string{"ref", "commit"}}, last)

		// re-run, cancel and approve, as the run's Actions page
		runURL := fmt.Sprintf("%s/runs/%d", pipelines, started.RunID)
		MakeRequest(t, NewRequest(t, "POST", runURL+"/rerun").AddTokenAuth(token), http.StatusConflict)
		cancelled := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", runURL+"/cancel").AddTokenAuth(token), http.StatusOK), &api.PipelineRunDetail{})
		assert.Equal(t, "cancelled", cancelled.Status)
		MakeRequest(t, NewRequest(t, "POST", runURL+"/cancel").AddTokenAuth(token), http.StatusConflict)
		resp = MakeRequest(t, NewRequest(t, "POST", runURL+"/approve").AddTokenAuth(token), http.StatusConflict)
		assert.Contains(t, DecodeJSON(t, resp, &api.AgentError{}).Message, "not waiting for approval")
		rerun := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", runURL+"/rerun").AddTokenAuth(token), http.StatusCreated), &api.PipelineRunStarted{})
		assert.Equal(t, started.RunID, unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: rerun.RunID}).RerunOfID)
		MakeRequest(t, NewRequest(t, "POST", pipelines+"/runs/999999/cancel").AddTokenAuth(token), http.StatusNotFound)
	})

	t.Run("NotManual", func(t *testing.T) {
		lint, err := anorak_service.CreateTrigger(ctx, codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "lint", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "master", Pipelines: "build.yaml",
			Events: []*anorak_model.EventConfig{{Type: "push"}}, Enabled: true,
		})
		require.NoError(t, err)
		lintRuns := fmt.Sprintf("%s/%d/runs", pipelines, lint.ID)
		writer := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
		lintRead := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d", pipelines, lint.ID)).AddTokenAuth(writer), http.StatusOK), &api.Pipeline{})
		assert.True(t, lintRead.CanRun, "a writer runs it without Run by hand, as ▶ Run now")
		started := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", lintRuns, map[string]any{}).AddTokenAuth(writer), http.StatusCreated), &api.PipelineRunStarted{})
		assert.False(t, started.Debug, "its own version, so it posts its check")
		// a debug run, on another version, takes an admin to cancel
		_, err = db.GetEngine(ctx).ID(started.RunID).Cols("debug").Update(&anorak_model.Run{Debug: true})
		require.NoError(t, err)
		resp := MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("%s/runs/%d/cancel", pipelines, started.RunID)).AddTokenAuth(writer), http.StatusForbidden)
		assert.Contains(t, DecodeJSON(t, resp, &api.AgentError{}).Message, "a debug run needs a repository admin")
	})

	t.Run("AgentToken", func(t *testing.T) {
		enableAnorakAgents(t, codeRepo.ID)
		conn := connectAnorakEngine(t, codeRepo.ID, user2.ID)
		perm, err := access_model.GetDoerRepoPermission(ctx, codeRepo, user2)
		require.NoError(t, err)
		created, err := anorak_service.RunAgentCommand(ctx, user2, perm, codeRepo, 0, anorak_service.AgentCommand{
			Op: anorak_service.OpCreate, Title: "Pipelines", BaseBranch: "master", Engine: "claude", Text: "look", IdempotencyKey: uuid.NewString(),
		})
		require.NoError(t, err)
		attempt, _, _, err := anorak_service.GrantLease(ctx, codeRepo, created.Index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		token := anorak_model.AgentPushToken(attempt)

		version := read(token).Version
		MakeRequest(t, NewRequest(t, "GET", pipeURL+"/run-preview").AddTokenAuth(token), http.StatusOK)
		agentWrites := []write{{"POST", pipelines, map[string]any{}}}
		for _, w := range append(writes, write{"POST", "/runs", map[string]any{}}) {
			agentWrites = append(agentWrites, write{w.method, pipeURL + w.path, w.body})
		}
		for _, op := range []string{"rerun", "cancel", "approve"} {
			agentWrites = append(agentWrites, write{"POST", pipelines + "/runs/1/" + op, nil})
		}
		type refusal struct {
			Message, Error, Group string
		}
		for _, w := range agentWrites {
			t.Run(w.method+w.path, func(t *testing.T) {
				resp := MakeRequest(t, NewRequestWithJSON(t, w.method, w.path, w.body).AddTokenAuth(token), http.StatusForbidden)
				r := DecodeJSON(t, resp, &refusal{})
				assert.Equal(t, []string{"needs_approval", "pipelines"}, []string{r.Error, r.Group}, "Pipelines and Actions starts at Ask me")
				assert.Contains(t, r.Message, `"Pipelines and Actions" is set to Ask me`)
			})
		}
		assertUnchanged(t, version)

		files, err := anorak_model.ListRunFiles(ctx, unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{RepoID: codeRepo.ID, TriggerID: trigger.ID}).ID)
		require.NoError(t, err)
		require.NotEmpty(t, files)
		rerun := fmt.Sprintf("/api/v1/repos/user2/repo1/actions/runs/%d/rerun", files[0].ActionRunID)
		resp := MakeRequest(t, NewRequest(t, "POST", rerun).AddTokenAuth(token), http.StatusForbidden)
		assert.Equal(t, "pipelines", DecodeJSON(t, resp, &refusal{}).Group, "the Actions API's re-run of a trigger run too")

		for _, path := range []string{ // the group the router's own reading of the path serves
			"/api/v1/repos/user2/repo1/pipelines/", "/api/v1//repos/user2//repo1/pipelines", "/api/v1/repos/User2/Repo1/pipelines",
		} {
			resp := MakeRequest(t, NewRequestWithJSON(t, "POST", path, map[string]any{}).AddTokenAuth(token), http.StatusForbidden)
			assert.Equal(t, "pipelines", DecodeJSON(t, resp, &refusal{}).Group, path)
		}
		resp = MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/repos/user2/repo1/", map[string]any{"archived": true}).AddTokenAuth(token), http.StatusForbidden)
		assert.Equal(t, "delete", DecodeJSON(t, resp, &refusal{}).Group, "archiving is Delete and move")
		resp = MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/repos/user2/repo1%2Fpipelines").AddTokenAuth(token), http.StatusForbidden)
		assert.Equal(t, "delete", DecodeJSON(t, resp, &refusal{}).Group, "an escaped slash stays in the repository's name, as the router reads it")
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: codeRepo.ID}).IsArchived)

		task := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTask{RepoID: codeRepo.ID, Index: created.Index})
		task.Permissions[agent.GroupPipelines] = agent.PermissionDo
		_, err = db.GetEngine(ctx).ID(task.ID).Cols("permissions").Update(task)
		require.NoError(t, err)
		resp = MakeRequest(t, NewRequestWithJSON(t, "POST", pipelines, map[string]any{}).AddTokenAuth(token), NoExpectedStatus)
		assert.NotEqual(t, http.StatusForbidden, resp.Code, "Do it reaches the handler")
		task.Permissions[agent.GroupPipelines] = agent.PermissionNever
		_, err = db.GetEngine(ctx).ID(task.ID).Cols("permissions").Update(task)
		require.NoError(t, err)
		resp = MakeRequest(t, NewRequest(t, "POST", rerun).AddTokenAuth(token), http.StatusForbidden)
		assert.Equal(t, "refused", DecodeJSON(t, resp, &refusal{}).Error)
	})

	t.Run("Links", func(t *testing.T) {
		links := "/api/v1/repos/user2/repo1/pipelines/links"
		got := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", links).AddTokenAuth(admin), http.StatusOK), &api.PipelineLinks{})
		linked := slices.ContainsFunc(got.Linked, func(l api.PipelineLink) bool { return l.FullName == "user2/repo2" })
		assert.True(t, linked || slices.Contains(got.Linkable, "user2/repo2"), "repo2 is linked or linkable")
		unlinked := DecodeJSON(t, MakeRequest(t, NewRequest(t, "DELETE", links+"/user2/repo2").AddTokenAuth(admin), http.StatusOK), &api.PipelineLinks{})
		assert.Contains(t, unlinked.Linkable, "user2/repo2")
		relinked := DecodeJSON(t, MakeRequest(t, NewRequest(t, "PUT", links+"/User2/Repo2").AddTokenAuth(admin), http.StatusOK), &api.PipelineLinks{})
		assert.Contains(t, relinked.Linked, api.PipelineLink{FullName: "user2/repo2"})
		MakeRequest(t, NewRequest(t, "PUT", links+"/user2/repo1").AddTokenAuth(admin), http.StatusUnprocessableEntity) // not a pipeline repository
		MakeRequest(t, NewRequest(t, "PUT", links+"/user2/nope").AddTokenAuth(admin), http.StatusNotFound)
		writer := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
		MakeRequest(t, NewRequest(t, "PUT", links+"/user2/repo2").AddTokenAuth(writer), http.StatusForbidden) // settings are for admins
	})

	t.Run("CIRepo", func(t *testing.T) { // its pipelines are its runs-here files' start rules, which it makes from the files
		resp := MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo2/pipelines").AddTokenAuth(admin), http.StatusOK)
		assert.JSONEq(t, `{"pipelines":[]}`, resp.Body.String())
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo2/pipelines", map[string]any{}).AddTokenAuth(admin), http.StatusForbidden)
	})
}
