// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakTaskDraft: an agent task's pipeline branch is its driver's draft on the Pipelines page, which they save to,
// promote and see in the switch; someone who can't promote asks for it, and others see it only then.
func TestAnorakTaskDraft(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		owner, writer := loginUser(t, user2.Name), loginUser(t, user4.Name)
		code, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "td", AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
		require.NoError(t, err)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, code, user4, perm_model.AccessModeWrite))
		if !code.UnitEnabled(ctx, unit_model.TypeActions) {
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: code.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}))
		}
		store := linkedPipelineRepo(t, user2, code)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, store, user4, perm_model.AccessModeWrite))
		gitRepo, err := git.OpenRepository(ctx, store)
		require.NoError(t, err)
		defer gitRepo.Close()
		head := func(branch string) string {
			id, err := gitRepo.GetBranchCommitID(ctx, branch)
			if err != nil {
				return ""
			}
			return id
		}
		const triage = "on:\n  issues:\n    types: [opened]\njobs:\n  label:\n    runs-on: x\n    steps:\n      - run: make\n"
		taskDraft := func(index int64, driver *user_model.User, title, branch string) *anorak_model.AgentTask {
			task := &anorak_model.AgentTask{OwnerID: code.OwnerID, RepoID: code.ID, Index: index, Title: title, Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: driver.ID, DriverID: driver.ID, Engine: "claude"}
			require.NoError(t, db.Insert(ctx, task))
			_, err := files_service.ChangeRepoFiles(ctx, store, user2, &files_service.ChangeRepoFilesOptions{
				OldBranch: store.DefaultBranch, NewBranch: branch, Message: "Add triage",
				Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: "pipelines/" + strings.ReplaceAll(branch, "/", "-") + ".yaml", ContentReader: strings.NewReader(triage)}},
			})
			require.NoError(t, err)
			require.NoError(t, db.Insert(ctx, &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: code.ID, CIRepoID: store.ID, Branch: branch, BaseSHA: head("main"), State: anorak_model.CIBranchReady}))
			return task
		}
		post := func(s *TestSession, path string, body any, status int) map[string]any {
			out := map[string]any{}
			require.NoError(t, json.Unmarshal(s.MakeRequest(t, NewRequestWithJSON(t, "POST", path, body), status).Body.Bytes(), &out))
			return out
		}
		page := func(s *TestSession, query string) *HTMLDoc {
			return NewHTMLParser(t, s.MakeRequest(t, NewRequest(t, "GET", "/user2/td/pipelines"+query), http.StatusOK).Body)
		}
		_, err = files_service.ChangeRepoFiles(ctx, store, user2, &files_service.ChangeRepoFilesOptions{
			OldBranch: store.DefaultBranch, Message: "Add live",
			Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: "pipelines/live.yaml", ContentReader: strings.NewReader(triage)}},
		})
		require.NoError(t, err)
		const branch = "td/agent-1"
		task := taskDraft(1, user2, "Label new issues", branch)

		t.Run("ChipAndLine", func(t *testing.T) {
			doc := page(owner, "?file=pipelines/live.yaml")
			line := doc.Find(`[data-testid="pipeline-task-draft"]`)
			assert.Contains(t, line.Text(), "Claude has a draft in Label new issues")
			link, _ := line.Find("a").Attr("href")
			assert.Contains(t, link, "ref="+url.QueryEscape(branch))
			onIt := page(owner, "?file=pipelines/live.yaml&ref_type=branch&ref="+url.QueryEscape(branch))
			assert.Zero(t, onIt.Find(`[data-testid="pipeline-task-draft"]`).Length(), "not on the draft it names")
			chip := onIt.Find(`[data-testid="task-draft-chip"]`)
			assert.Contains(t, chip.Text(), "Label new issues", "the task's page says whose change it is")
			back, _ := chip.Find("a").Attr("href")
			assert.NotContains(t, back, url.QueryEscape(branch), "back to the live version")

			assert.Zero(t, page(writer, "?file=pipelines/live.yaml&ref_type=branch&ref="+url.QueryEscape(branch)).Find(`[data-testid="task-draft-chip"]`).Length(), "only its driver sees it")
			assert.Zero(t, page(writer, "?file=pipelines/live.yaml").Find(`[data-testid="pipeline-task-draft"]`).Length())
		})

		t.Run("Save", func(t *testing.T) {
			p := "pipelines/td-agent-1.yaml"
			blob, err := anorak_service.PipelineFileBlobID(ctx, store, head(branch), p)
			require.NoError(t, err)
			edit := map[string]any{"path": p, "op": "update", "content": triage + "  more:\n    runs-on: x\n    steps:\n      - run: true\n", "blob": blob}
			post(writer, "/user2/td-ci/pipelines/draft", map[string]any{"branch": branch, "files": []any{edit}}, http.StatusNotFound)
			before := head(branch)
			out := post(owner, "/user2/td-ci/pipelines/draft", map[string]any{"branch": branch, "files": []any{edit}}, http.StatusOK)
			assert.Equal(t, branch, out["branch"], "onto the task's draft, not the driver's own")
			commit, err := gitRepo.GetCommit(ctx, head(branch))
			require.NoError(t, err)
			parent, _ := commit.ParentID(0)
			assert.Equal(t, before, parent.String())
			assert.Empty(t, head("drafts/2"))
		})

		t.Run("TryKeepsDraftsApart", func(t *testing.T) {
			p := "pipelines/td-agent-1.yaml"
			post(owner, "/user2/td-ci/pipelines/draft", map[string]any{"branch": "main", "files": []any{map[string]any{"path": p, "op": "create", "content": triage}}}, http.StatusOK)
			run := func(draft string) int64 {
				check := post(owner, "/user2/td-ci/pipelines/try", map[string]any{"check": true, "branch": draft, "file": p}, http.StatusOK)
				out := post(owner, "/user2/td-ci/pipelines/try", map[string]any{"branch": draft, "file": p, "repo_id": code.ID, "ref": "refs/heads/main", "head": check["head"]}, http.StatusOK)
				id, ok := out["run_id"].(float64)
				require.True(t, ok)
				return int64(id)
			}
			onTask, onOwn := run(branch), run("")
			assert.Equal(t, branch, unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: onTask}).DraftBranch)
			assert.NotEqual(t, anorak_model.RunCancelled, unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: onTask}).Status, "the own draft's try of the same file doesn't replace the task draft's")
			assert.Equal(t, "drafts/2", unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: onOwn}).DraftBranch)
			post(owner, "/user2/td-ci/pipelines/draft/discard", map[string]any{"head": head("drafts/2")}, http.StatusOK)
		})

		t.Run("Promote", func(t *testing.T) {
			post(writer, "/user2/td-ci/pipelines/promote", map[string]any{"check": true, "branch": branch}, http.StatusNotFound)
			check := post(owner, "/user2/td-ci/pipelines/promote", map[string]any{"check": true, "branch": branch}, http.StatusOK)
			assert.Equal(t, head(branch), check["head"])
			out := post(owner, "/user2/td-ci/pipelines/promote", map[string]any{"head": check["head"], "branch": branch}, http.StatusOK)
			assert.NotEqual(t, true, out["waiting"])
			assert.Empty(t, head(branch), "promoted: the task starts it again from production")
			row := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentCIBranch{TaskID: task.ID})
			assert.Positive(t, row.PullID, "its merge reaches the task")
			versions, _, err := anorak_service.ListVersions(ctx, store, "", 1)
			require.NoError(t, err)
			assert.Equal(t, "Claude", versions[0].Agent, "History names the agent")
			assert.Zero(t, page(owner, "?file=pipelines/live.yaml").Find(`[data-testid="pipeline-task-draft"]`).Length(), "nothing left to show")
		})

		t.Run("Ask", func(t *testing.T) {
			const asked = "td/agent-2"
			taskDraft(2, user4, "Writer's pipeline", asked)
			check := post(writer, "/user2/td-ci/pipelines/promote", map[string]any{"check": true, "branch": asked}, http.StatusOK)
			assert.Equal(t, true, check["ask"])
			assert.Equal(t, true, post(writer, "/user2/td-ci/pipelines/promote", map[string]any{"head": check["head"], "branch": asked, "reviewers": []int64{2}}, http.StatusOK)["waiting"])
			line := page(owner, "").Find(`[data-testid="pipeline-ask"]`)
			assert.Contains(t, line.Text(), "user4 asks to promote")
			link, _ := line.Find("a").Attr("href")
			assert.Contains(t, link, "ref="+url.QueryEscape(asked))
			check = post(owner, "/user2/td-ci/pipelines/promote", map[string]any{"check": true, "branch": asked}, http.StatusOK)
			post(owner, "/user2/td-ci/pipelines/promote", map[string]any{"head": check["head"], "branch": asked}, http.StatusOK)
			assert.Empty(t, head(asked))
		})
	})
}
