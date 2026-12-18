// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakWorkflowMove: a code repo's workflow files get the move card on Triggers and Files for its admins, its
// button starts one Work task into a linked or new pipeline repo, and Dismiss hides it except from + Add node's link.
func TestAnorakWorkflowMove(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		owner, writer := loginUser(t, user2.Name), loginUser(t, user4.Name)
		const job = "jobs:\n  build:\n    runs-on: x\n    steps: [{run: make}]\n"
		newRepo := func(name string) *repo_model.Repository {
			repo, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: name, AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
			require.NoError(t, err)
			if !repo.UnitEnabled(ctx, unit.TypeActions) {
				require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: repo.ID, Type: unit.TypeActions, Config: &repo_model.ActionsConfig{}}))
			}
			testCreateFileInBranch(t, user2, repo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{
				".github/workflows/ci.yml":      "on: push\n" + job,
				".github/workflows/release.yml": "on:\n  release:\n    types: [published]\n" + job,
			})
			enableAnorakAgents(t, repo.ID)
			return repo
		}
		page := func(sess *TestSession, link string) *HTMLDoc {
			return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body)
		}
		start := func(repo *repo_model.Repository, values map[string]string) string {
			return owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/"+repo.FullName()+"/triggers/move-workflows", values), http.StatusSeeOther).Header().Get("Location")
		}

		repo := newRepo("move-linked")
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, user4, perm_model.AccessModeWrite))
		base := "/" + repo.FullName()
		ci := linkedPipelineRepo(t, user2, repo)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ci, user4, perm_model.AccessModeWrite))

		t.Run("Card", func(t *testing.T) {
			doc := page(owner, base+"/pipelines")
			assert.Contains(t, doc.Find("[data-pipelines-welcome] #move-workflows").Text(), "2 workflows already run from the code", "on the first-pipeline page")
			assert.Contains(t, doc.Find("#move-workflows").Text(), "has no agent host yet")
			assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", base+"/pipelines?workflow=ci.yml"), http.StatusOK).Body.String(), "pipelines?move=1#move-workflows", "+ Add node links to it")
			assert.Equal(t, base+"/pipelines?move=1", owner.MakeRequest(t, NewRequest(t, "GET", base+"/triggers?move=1"), http.StatusFound).Header().Get("Location"), "the Triggers page's old link too")

			assert.Zero(t, page(writer, base+"/pipelines").Find("#move-workflows").Length(), "admins only: moving adds start rules")
			assert.NotContains(t, writer.MakeRequest(t, NewRequest(t, "GET", base+"/pipelines?workflow=ci.yml"), http.StatusOK).Body.String(), "move=1")
			owner.MakeRequest(t, NewRequest(t, "GET", "/"+ci.FullName()+"/pipelines"), http.StatusOK) // its own tab
		})

		connectAnorakEngine(t, repo.ID, user2.ID)
		t.Run("Start", func(t *testing.T) {
			doc := page(owner, base+"/pipelines?move=1")
			assert.Zero(t, doc.Find(`#move-workflows select`).Length(), "one linked pipeline repository: no picker")
			assert.Equal(t, 1, doc.Find(`#move-workflows button[data-move-into="`+ci.FullName()+`"]`).Length(), "the button names it")
			loc := start(repo, map[string]string{})
			index, err := strconv.ParseInt(strings.TrimPrefix(loc, base+"/agents/"), 10, 64)
			require.NoError(t, err, loc)
			task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
			require.NoError(t, err)
			require.True(t, has)
			assert.Equal(t, "Move workflows to pipelines", task.Title)
			assert.Equal(t, agent.PhaseBuild, task.Phase)
			move, err := anorak_model.GetWorkflowMove(ctx, repo.ID)
			require.NoError(t, err)
			assert.Equal(t, task.Index, move.TaskIndex)

			assert.Equal(t, loc, start(repo, nil), "a second click opens the same task")
			assert.Contains(t, page(owner, base+"/pipelines").Find("#move-workflows").Text(), "Moving them in")
		})

		t.Run("Dismiss", func(t *testing.T) {
			owner.MakeRequest(t, NewRequestWithValues(t, "POST", base+"/triggers/move-workflows/dismiss", map[string]string{"redirect_to": base + "/pipelines"}), http.StatusSeeOther)
			assert.Zero(t, page(owner, base+"/pipelines").Find("#move-workflows").Length())
			assert.Equal(t, 1, page(owner, base+"/pipelines?move=1").Find("#move-workflows").Length(), "+ Add node's link still shows it")
			writer.MakeRequest(t, NewRequest(t, "POST", base+"/triggers/move-workflows/dismiss"), http.StatusNotFound)
		})

		t.Run("MergeTurnsTriggersOn", func(t *testing.T) {
			move, err := anorak_model.GetWorkflowMove(ctx, repo.ID)
			require.NoError(t, err)
			task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, move.TaskIndex)
			require.NoError(t, err)
			_, err = files_service.ChangeRepoFiles(ctx, ci, user2, &files_service.ChangeRepoFilesOptions{ // the task's pipeline change
				OldBranch: ci.DefaultBranch, NewBranch: "anorak/move", Message: "Move the workflows",
				Files: []*files_service.ChangeRepoFile{{Operation: "create", TreePath: "move-linked/ci.yml", ContentReader: strings.NewReader("on:\n  workflow_call:\n  push:\n    branches: [main]\n" + job)}},
			})
			require.NoError(t, err)
			require.NoError(t, db.Insert(ctx, &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: repo.ID, CIRepoID: ci.ID, Branch: "anorak/move", State: anorak_model.CIBranchReady}))
			ownerToken := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteRepository)
			ciPull := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/"+ci.FullName()+"/pulls", &api.CreatePullRequestOption{
				Head: "anorak/move", Base: ci.DefaultBranch, Title: "Move the workflows",
			}).AddTokenAuth(ownerToken), http.StatusCreated), &api.PullRequest{})
			testPullMerge(t, owner, user2.Name, ci.Name, strconv.FormatInt(ciPull.Index, 10), MergeOptions{Style: repo_model.MergeStyleMerge})
			var tr *anorak_model.Trigger
			require.Eventually(t, func() bool {
				rows, err := anorak_model.ListFileTriggers(ctx, repo.ID, ci.ID)
				if err != nil || len(rows) != 1 {
					return false
				}
				tr = rows[0]
				return true
			}, 10*time.Second, 50*time.Millisecond, "the merge makes the file's start rule")
			assert.Equal(t, "ci", tr.Name)
			assert.Equal(t, "move-linked/ci.yml", tr.File)
			require.False(t, tr.Enabled, "off until the code repo's pull request merges")

			_, err = files_service.ChangeRepoFiles(ctx, repo, user2, &files_service.ChangeRepoFilesOptions{
				OldBranch: "main", NewBranch: "move-out", Message: "Remove the moved workflows",
				Files: []*files_service.ChangeRepoFile{{Operation: "delete", TreePath: ".github/workflows/ci.yml"}},
			})
			require.NoError(t, err)
			token := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteRepository)
			pr := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/"+repo.FullName()+"/pulls", &api.CreatePullRequestOption{
				Head: "move-out", Base: "main", Title: "Remove the moved workflows",
			}).AddTokenAuth(token), http.StatusCreated), &api.PullRequest{})
			_, err = db.GetEngine(ctx).Where("repo_id = ? AND `index` = ?", repo.ID, move.TaskIndex).Cols("pr_index").Update(&anorak_model.AgentTask{PRIndex: pr.Index})
			require.NoError(t, err)
			testPullMerge(t, owner, user2.Name, repo.Name, strconv.FormatInt(pr.Index, 10), MergeOptions{Style: repo_model.MergeStyleMerge})

			merged, err := issues_model.GetPullRequestByIndex(ctx, repo.ID, pr.Index)
			require.NoError(t, err)
			tr, err = anorak_model.GetTrigger(ctx, repo.ID, tr.ID)
			require.NoError(t, err)
			assert.True(t, tr.Enabled, "on before the merge lands")
			require.Eventually(t, func() bool {
				has, err := db.GetEngine(ctx).Exist(&anorak_model.Run{TriggerID: tr.ID, CommitSHA: merged.MergedCommitID})
				return err == nil && has
			}, 10*time.Second, 50*time.Millisecond, "the merge commit's own push runs it")
			has, err := db.GetEngine(ctx).Exist(&actions_model.ActionRun{RepoID: repo.ID, WorkflowID: "ci.yml", CommitSHA: merged.MergedCommitID})
			require.NoError(t, err)
			assert.False(t, has, "and not the workflow it replaced")
		})

		t.Run("PickLinked", func(t *testing.T) {
			fresh := newRepo("move-new")
			host, err := anorak_service.RepoAgentHost(ctx, repo)
			require.NoError(t, err)
			require.NoError(t, anorak_service.SetRepoAgentHost(ctx, fresh, host.ID))
			fbase := "/" + fresh.FullName()
			assert.Contains(t, page(owner, fbase+"/pipelines").Find("[data-pipelines-empty] a[href='?move=1#move-workflows']").Text(), "Move them to a pipeline repository")
			doc := page(owner, fbase+"/pipelines?move=1")
			assert.Contains(t, doc.Find("#move-workflows [data-move-none]").Text(), "Moving needs a pipeline repository linked to this one", "nothing linked: Make one or Link one")
			assert.Equal(t, 1, doc.Find(`#move-workflows a[href*="/repo/create?"][href*="repo_type=pipeline"]`).Length())
			assert.Equal(t, fbase+"/pipelines", start(fresh, map[string]string{}), "nothing starts")
			move, err := anorak_model.GetWorkflowMove(ctx, fresh.ID)
			require.NoError(t, err)
			assert.Zero(t, move.TaskIndex)
			unittest.AssertNotExistsBean(t, &repo_model.Repository{OwnerID: user2.ID, LowerName: "move-new-ci"}) // no store is made

			pipelineRepo := func(name string) *repo_model.Repository {
				r, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: name, AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
				require.NoError(t, err)
				require.NoError(t, anorak_model.MarkPipelineRepo(ctx, r))
				_, err = anorak_model.AddCILink(ctx, fresh.ID, r.ID, user2.ID)
				require.NoError(t, err)
				return r
			}
			teamCI, appCI := pipelineRepo("team-ci"), pipelineRepo("app-ci")
			_, err = anorak_model.AddCILink(ctx, repo.ID, teamCI.ID, user2.ID)
			require.NoError(t, err)
			options := page(owner, fbase+"/pipelines?move=1").Find("#move-workflows select[name=ci_repo] option")
			require.Equal(t, 2, options.Length(), "two linked: the person picks")
			assert.Contains(t, options.Text(), "user2/team-ci · linked to 1 more", "a pipeline repository others link says so")
			assert.Equal(t, fbase+"/pipelines", start(fresh, map[string]string{}), "none picked")
			assert.Equal(t, fbase+"/pipelines", start(fresh, map[string]string{"ci_repo": strconv.FormatInt(ci.ID, 10)}), "only a linked one")
			loc := start(fresh, map[string]string{"ci_repo": strconv.FormatInt(appCI.ID, 10)})
			index, err := strconv.ParseInt(strings.TrimPrefix(loc, fbase+"/agents/"), 10, 64)
			require.NoError(t, err, loc)
			prompt, err := anorak_service.WorkflowMovePrompt(ctx, fresh, appCI)
			require.NoError(t, err)
			assert.Contains(t, prompt, "Move this repository's workflows to pipelines in user2/app-ci.")
			task, _, err := anorak_model.GetAgentTask(ctx, fresh.ID, index)
			require.NoError(t, err)
			assert.Equal(t, "Move workflows to pipelines", task.Title)
		})
	})
}
