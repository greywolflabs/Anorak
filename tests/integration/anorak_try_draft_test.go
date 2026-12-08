// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakTryDraft runs user2's saved draft of td/app's pipelines on a feature branch, a tag and a pull request:
// production, statuses, last runs and trigger history stay as they were. user4 saves drafts through a team without
// Actions, so may not try them.
func TestAnorakTryDraft(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		owner := loginUser(t, "user2")
		token := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository)
		apiAs := func(method, path string, body any, status int) {
			req := NewRequestWithJSON(t, method, path, body).AddTokenAuth(token)
			if body == nil {
				req = NewRequest(t, method, path).AddTokenAuth(token)
			}
			MakeRequest(t, req, status)
		}
		apiAs("POST", "/api/v1/orgs", map[string]any{"username": "td"}, http.StatusCreated)
		apiAs("POST", "/api/v1/orgs/td/repos", map[string]any{"name": "app", "auto_init": true, "readme": "Default", "default_branch": "main"}, http.StatusCreated)
		var team api.Team
		req := NewRequestWithJSON(t, "POST", "/api/v1/orgs/td/teams", map[string]any{"name": "writers", "permission": "write", "units": []string{"repo.code", "repo.pulls"}}).AddTokenAuth(token)
		require.NoError(t, json.Unmarshal(MakeRequest(t, req, http.StatusCreated).Body.Bytes(), &team))
		apiAs("PUT", fmt.Sprintf("/api/v1/teams/%d/members/user4", team.ID), nil, http.StatusNoContent)
		apiAs("PUT", fmt.Sprintf("/api/v1/teams/%d/repos/td/app", team.ID), nil, http.StatusNoContent)
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "td", LowerName: "app"})
		if !code.UnitEnabled(ctx, unit_model.TypeActions) {
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: code.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}))
		}
		store, _, err := anorak_service.EnsureOwnStore(ctx, user2, code)
		require.NoError(t, err)

		const live = "on: workflow_dispatch\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: make\n"
		apiAs("POST", "/api/v1/repos/td/app-ci/contents/pipelines/build.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(live))}, http.StatusCreated)
		trigger := unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{RepoID: code.ID, File: "pipelines/build.yaml"})
		testCreateFileInBranch(t, user2, code, createFileInBranchOptions{OldBranch: "main", NewBranch: "feature/x"}, map[string]string{"feature.txt": "x"})
		feature, err := git_model.GetBranchExisting(ctx, code.ID, "feature/x")
		require.NoError(t, err)

		// the draft adds a step and agent nodes, which wait behind build (no runner takes ubuntu-latest here), and a new pipeline
		draft := "concurrency: ci\non: workflow_dispatch\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: make\n      - run: make lint\n" +
			"  review:\n    needs: build\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {engine: claude, prompt: check it, when-no-starter: user5}\n" +
			"  mine:\n    needs: build\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {engine: claude, prompt: check it, when-no-starter: user2}\n"
		const lib = "on: workflow_call\njobs:\n  step:\n    runs-on: ubuntu-latest\n    concurrency: deploy\n    steps:\n      - run: true\n"
		const brand = "on:\n  workflow_call:\n    inputs:\n      env: {type: string, required: true}\njobs:\n  hello:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ${{ inputs.env }}\n"
		owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/td/app-ci/pipelines/draft", map[string]any{"branch": "main", "files": []map[string]any{
			{"path": "pipelines/build.yaml", "op": "update", "content": draft, "blob": pipelineBlob(t, store, "main", "pipelines/build.yaml")},
			{"path": "pipelines/brand.yaml", "op": "create", "content": brand},
			{"path": "pipelines/lib.yaml", "op": "create", "content": lib},
		}}), http.StatusOK)

		type check struct {
			Head     string   `json:"head"`
			Files    []string `json:"files"`
			File     string   `json:"file"`
			RepoID   int64    `json:"repo_id"`
			Branches []string `json:"branches"`
			Pulls    []struct {
				Index int64  `json:"index"`
				Ref   string `json:"ref"`
			} `json:"pulls"`
			Params []struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		ask := func(body map[string]any) check {
			body["check"] = true
			var c check
			require.NoError(t, json.Unmarshal(owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/td/app-ci/pipelines/try", body), http.StatusOK).Body.Bytes(), &c))
			return c
		}
		try := func(body map[string]any, status int) map[string]any {
			out := map[string]any{}
			require.NoError(t, json.Unmarshal(owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/td/app-ci/pipelines/try", body), status).Body.Bytes(), &out))
			return out
		}
		latest := func(id int64) *anorak_model.Run {
			return unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: id})
		}
		started := func(out map[string]any) *anorak_model.Run {
			id, ok := out["run_id"].(float64)
			require.True(t, ok)
			return latest(int64(id))
		}

		c := ask(map[string]any{"page": "pipelines/build.yaml"})
		assert.Equal(t, "pipelines/build.yaml", c.Files[0], "the page's pipeline first, then what the draft changes")
		assert.ElementsMatch(t, []string{"pipelines/build.yaml", "pipelines/brand.yaml", "pipelines/lib.yaml"}, c.Files)
		assert.Equal(t, code.ID, c.RepoID, "a store's drafts run in its own code repo")
		assert.Equal(t, "main", c.Branches[0])
		assert.Contains(t, c.Branches, "feature/x")
		assert.Equal(t, []string{"env"}, []string{ask(map[string]any{"file": "pipelines/brand.yaml"}).Params[0].Name})

		var first *anorak_model.Run
		t.Run("OnABranch", func(t *testing.T) {
			out := try(map[string]any{"file": "pipelines/build.yaml", "repo_id": code.ID, "ref": "refs/heads/feature/x", "head": c.Head}, http.StatusOK)
			first = started(out)
			assert.True(t, first.Draft && first.Debug && first.NoStatus)
			assert.Zero(t, first.TriggerID)
			assert.Equal(t, c.Head, first.CICommitSHA, "the saved draft runs, not production")
			assert.Equal(t, feature.CommitID, first.CommitSHA)
			assert.Equal(t, user2.ID, first.TriggerUserID)
			actionRun := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: code.ID, WorkflowCommitSHA: c.Head})
			assert.Equal(t, "workflow_dispatch", string(actionRun.Event), "it declares workflow_dispatch, so it runs as a run by hand")
			attempt := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunAttempt{RunID: actionRun.ID})
			assert.Equal(t, "anorak-draft-2-ci", attempt.ConcurrencyGroup, "its concurrency never meets a real run's")
			prefix, err := actions_service.ConcurrencyPrefix(ctx, actionRun) // as Actions asks it for jobs it evaluates later, called files' too
			require.NoError(t, err)
			assert.Equal(t, "anorak-draft-2-", prefix, "nor do the groups of the jobs it runs later")

			statuses, err := git_model.GetLatestCommitStatus(ctx, code.ID, feature.CommitID, db.ListOptionsAll)
			require.NoError(t, err)
			assert.Empty(t, statuses, "a draft run posts no status")
			shown, err := anorak_model.LatestShownRuns(ctx, code.ID)
			require.NoError(t, err)
			assert.NotContains(t, shown, trigger.ID, "it isn't the pipeline's last run")
			unittest.AssertCount(t, &anorak_model.TriggerHistory{TriggerID: trigger.ID, Action: anorak_model.TriggerHistoryRun}, 0)

			page := owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprint(out["link"])), http.StatusOK).Body.String()
			assert.Contains(t, page, `data-testid="draft-run-chip"`)
			assert.Contains(t, page, "Draft run · on feature/x")
			assert.Contains(t, page, "user2&#39;s draft", "the start card names who tried it, not the pipeline's uses")
			runs := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/td/app/pipelines/runs"), http.StatusOK).Body)
			assert.Equal(t, "draft run", strings.TrimSpace(runs.Find(fmt.Sprintf("#run-tr-%d .pipelines-tag-draft", first.ID)).Text()))

			name := func(node string) (string, error) {
				u, err := anorak_service.NodeActor(ctx, actionRun, "pipelines/build.yaml", node)
				if err != nil {
					return "", err
				}
				return u.Name, nil
			}
			got, err := name("mine")
			require.NoError(t, err)
			assert.Equal(t, "user2", got, "its agent steps act as the person trying it")
			_, err = name("review")
			assert.EqualError(t, err, "A draft run acts only as user2, and this node is set to act as user5")
			_, err = anorak_service.RerunRun(ctx, user2, first)
			assert.ErrorIs(t, err, util.ErrInvalidArgument)
		})

		t.Run("NewPipelineOnATag", func(t *testing.T) {
			apiAs("POST", "/api/v1/repos/td/app/tags", map[string]any{"tag_name": "v1", "target": "main"}, http.StatusCreated)
			out := try(map[string]any{"file": "pipelines/brand.yaml", "repo_id": code.ID, "ref": "refs/tags/v1", "head": c.Head}, http.StatusUnprocessableEntity)
			assert.Contains(t, out["fields"], "params.env")
			out = try(map[string]any{"file": "pipelines/brand.yaml", "repo_id": code.ID, "ref": "refs/tags/v1", "head": c.Head, "params": map[string]any{"env": "dev"}}, http.StatusOK)
			run := started(out)
			assert.Equal(t, "refs/tags/v1", run.Ref, "a pipeline only in the draft, with no start rule, tries")
			assert.Equal(t, map[string]any{"env": "dev"}, run.Params)
			assert.Equal(t, anorak_model.RunRunning, latest(first.ID).Status, "another pipeline's try leaves it")
		})

		t.Run("OnAPullRequest", func(t *testing.T) {
			apiAs("POST", "/api/v1/repos/td/app/pulls", map[string]any{"head": "feature/x", "base": "main", "title": "Feature"}, http.StatusCreated)
			pull := ask(map[string]any{}).Pulls[0]
			out := try(map[string]any{"file": "pipelines/build.yaml", "repo_id": code.ID, "ref": pull.Ref, "head": c.Head}, http.StatusOK)
			run := started(out)
			assert.Equal(t, pull.Ref, run.Ref)
			assert.Equal(t, feature.CommitID, run.CommitSHA)
			assert.Equal(t, anorak_model.RunCancelled, latest(first.ID).Status, "a new try of the pipeline stops the earlier one")
			assert.Equal(t, fmt.Sprintf("replaced by draft run #%d", run.ID), latest(first.ID).Message)
			try(map[string]any{"file": "pipelines/build.yaml", "repo_id": code.ID, "ref": "refs/pull/99/head", "head": c.Head}, http.StatusUnprocessableEntity)
		})

		t.Run("Refused", func(t *testing.T) {
			assert.Equal(t, true, try(map[string]any{"file": "pipelines/build.yaml", "repo_id": code.ID, "ref": "refs/heads/main", "head": strings.Repeat("0", 40)}, http.StatusConflict)["moved"])
			user4 := loginUser(t, "user4")
			doc := NewHTMLParser(t, user4.MakeRequest(t, NewRequest(t, "GET", "/td/app/pipelines?file=pipelines/build.yaml"), http.StatusOK).Body)
			raw, ok := doc.Find("[data-editor]").Attr("data-editor")
			require.True(t, ok, "user4 saves drafts here")
			assert.NotContains(t, raw, "try_link", "but without Actions write gets no Try draft")
			user4.MakeRequest(t, NewRequestWithJSON(t, "POST", "/td/app-ci/pipelines/draft", map[string]any{"branch": "main", "files": []map[string]any{
				{"path": "pipelines/other.yaml", "op": "create", "content": brand},
			}}), http.StatusOK)
			user4.MakeRequest(t, NewRequestWithJSON(t, "POST", "/td/app-ci/pipelines/try", map[string]any{"check": true}), http.StatusForbidden)
			loginUser(t, "user5").MakeRequest(t, NewRequestWithJSON(t, "POST", "/td/app-ci/pipelines/try", map[string]any{"check": true}), http.StatusNotFound)
		})

		production, err := git.GetBranchCommitID(ctx, store, "main")
		require.NoError(t, err)
		assert.NotEqual(t, c.Head, production, "production never took the draft")
	})
}

// pipelineBlob is a pipeline file's blob at a branch of a pipeline repo, as a save on that branch names it.
func pipelineBlob(t *testing.T, repo *repo_model.Repository, branch, p string) string {
	gitRepo, err := git.OpenRepository(t.Context(), repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	head, err := gitRepo.GetBranchCommitID(t.Context(), branch)
	require.NoError(t, err)
	b, err := anorak_service.PipelineFileBlobID(t.Context(), repo, head, p)
	require.NoError(t, err)
	return b
}
