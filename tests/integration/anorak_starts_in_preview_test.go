// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakStartsInPreview: a pipeline repository's save check says what starts each changed pipeline in the code
// repositories linking it that the saver can read, and refuses a change that would leave one without its start rule
// there; a linking repository the saver can't read is neither checked nor named.
func TestAnorakStartsInPreview(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		const job = "jobs:\n  b:\n    runs-on: x\n    steps: [{run: make}]\n"
		app, ci, _ := newAnorakRepos(t, user2, "preview", map[string]string{"build.yaml": "on: push\n" + job, "other.yaml": "on: workflow_call\n" + job})
		hidden, err := repo_service.CreateRepositoryDirectly(ctx, user4, user4, repo_service.CreateRepoOptions{Name: "hidden", IsPrivate: true, AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
		require.NoError(t, err)
		if !hidden.UnitEnabled(ctx, unit_model.TypeActions) {
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: hidden.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}))
		}
		byHand := func(repo *repo_model.Repository, by *user_model.User, name string) {
			require.NoError(t, anorak_model.InsertTrigger(ctx, &anorak_model.Trigger{
				OwnerID: repo.OwnerID, RepoID: repo.ID, CreatedBy: by.ID, Name: name, CIRepoID: ci.ID, CIRefType: anorak_model.CIRefBranch,
				Stages: [][]string{{"other.yaml"}}, Enabled: true, Events: []*anorak_model.EventConfig{{Type: "pull_request"}},
			}))
		}
		byHand(app, user2, "deploy")
		byHand(hidden, user4, "secret")
		require.NoError(t, anorak_service.LinkCIRepo(ctx, user2, app, ci))
		_, err = anorak_model.AddCILink(ctx, hidden.ID, ci.ID, user4.ID) // a repository user2 can't read, linking user2's
		require.NoError(t, err)
		buildRow := func() *anorak_model.Trigger {
			list, err := anorak_model.ListFileTriggers(ctx, app.ID, ci.ID)
			require.NoError(t, err)
			for _, r := range list {
				if r.File == "build.yaml" {
					return r
				}
			}
			require.FailNow(t, "no build.yaml row in the code repository")
			return nil
		}

		gitRepo, err := git.OpenRepository(ctx, ci)
		require.NoError(t, err)
		defer gitRepo.Close()
		token := getTokenForLoggedInUser(t, loginUser(t, "user2"), auth_model.AccessTokenScopeWriteRepository)
		rows := "/api/v1/repos/" + ci.FullName() + "/pipelines/unsaved"
		// checkAll keeps an unsaved change per file (path, op, content), answers the save check's body, then drops them
		checkAll := func(status int, files ...[3]string) string {
			head, err := gitRepo.GetBranchCommitID(ctx, "main")
			require.NoError(t, err)
			var picks []any
			for _, f := range files {
				file := map[string]any{"path": f[0], "op": f[1], "content": f[2]}
				if f[1] != "create" {
					blob, err := anorak_service.PipelineFileBlobID(ctx, ci, head, f[0])
					require.NoError(t, err)
					file["blob"] = blob
				}
				var row api.PipelineUnsaved
				resp := MakeRequest(t, NewRequestWithJSON(t, "PUT", rows+"/files/"+f[0], map[string]any{"version": 0, "base": head, "files": []any{file}}).AddTokenAuth(token), http.StatusOK)
				require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &row))
				defer MakeRequest(t, NewRequest(t, "DELETE", rows+"/files/"+f[0]+"?version="+strconv.FormatInt(row.Version, 10)).AddTokenAuth(token), http.StatusNoContent)
				picks = append(picks, map[string]any{"path": row.Path, "version": row.Version})
			}
			return MakeRequest(t, NewRequestWithJSON(t, "POST", rows+"/check", map[string]any{"rows": picks}).AddTokenAuth(token), status).Body.String()
		}
		check := func(path, op, content string, status int) string {
			return checkAll(status, [3]string{path, op, content})
		}
		startsIn := func(body string) *api.PipelineStartsInChange {
			var c api.PipelineUnsavedCheck
			require.NoError(t, json.Unmarshal([]byte(body), &c))
			require.Len(t, c.Files, 1)
			require.NotNil(t, c.Files[0].StartsIn, body)
			return c.Files[0].StartsIn
		}

		t.Run("StatusTaken", func(t *testing.T) {
			body := check("deploy.yaml", "create", "on: push\n"+job, http.StatusUnprocessableEntity)
			assert.Contains(t, body, "in "+app.FullName()+": the pipeline deploy already posts anorak/deploy")
			assert.NotContains(t, body, hidden.Name)
		})
		t.Run("UnreadableNotChecked", func(t *testing.T) {
			body := check("secret.yaml", "create", "on: push\n"+job, http.StatusOK)
			s := startsIn(body)
			assert.Equal(t, []*api.PipelineStartsInRepo{{Repo: app.FullName(), On: true, NextPush: "main"}}, s.Repos)
			assert.Equal(t, []string{"push"}, s.Added)
			assert.NotContains(t, body, hidden.Name)
		})
		t.Run("WaitsForNothing", func(t *testing.T) {
			body := check("after.yaml", "create", "on:\n  workflow_run:\n    triggers: [nothing]\n"+job, http.StatusUnprocessableEntity)
			assert.Contains(t, body, "in "+app.FullName()+": on: workflow_run waits for nothing, which no pipeline of this repository posts")
		})
		t.Run("WaitsForOneMadeThere", func(t *testing.T) { // the sync writes the pipeline repository's own rows last
			body := checkAll(http.StatusOK, [3]string{"made.yaml", "create", "on: push\n" + job},
				[3]string{"here.yaml", "create", "on:\n  workflow_run:\n    triggers: [" + app.FullName() + "/made]\nanorak:\n  runs-here: true\n" + job})
			assert.Contains(t, body, `"runs_here":"on"`)
		})
		t.Run("WaitsForOneRefused", func(t *testing.T) {
			body := checkAll(http.StatusUnprocessableEntity, [3]string{"first.yaml", "create", "on:\n  workflow_run:\n    triggers: [" + hidden.FullName() + "/secret]\n" + job},
				[3]string{"second.yaml", "create", "on:\n  workflow_run:\n    triggers: [first]\n" + job})
			assert.Contains(t, body, "on: workflow_run waits for "+hidden.FullName()+"/secret, which no pipeline you can read posts", "one message for a repository user2 can't read")
			assert.Contains(t, body, "in "+app.FullName()+": on: workflow_run waits for first, which no pipeline of this repository posts")
		})
		t.Run("OffThere", func(t *testing.T) {
			row := buildRow()
			row.Enabled = false
			require.NoError(t, anorak_model.UpdateTrigger(ctx, row, "enabled"))
			defer func() {
				row.Enabled = true
				require.NoError(t, anorak_model.UpdateTrigger(ctx, row, "enabled"))
			}()
			s := startsIn(check("build.yaml", "update", "on: [push, pull_request]\n"+job, http.StatusOK))
			assert.Equal(t, []*api.PipelineStartsInRepo{{Repo: app.FullName()}}, s.Repos, "switched off there: no next push")
			assert.Equal(t, []string{"pull_request"}, s.Added)
		})
		t.Run("WaitForEachOther", func(t *testing.T) {
			body := checkAll(http.StatusUnprocessableEntity, [3]string{"loop-a.yaml", "create", "on:\n  workflow_run:\n    triggers: [loop-b]\n" + job},
				[3]string{"loop-b.yaml", "create", "on:\n  workflow_run:\n    triggers: [loop-a]\n" + job})
			assert.Contains(t, body, "in "+app.FullName()+": on: workflow_run waits for loop-b, which no pipeline of this repository posts")
		})
		t.Run("WaitsForOldName", func(t *testing.T) { // the sync renames build before it makes later.yaml
			body := checkAll(http.StatusUnprocessableEntity, [3]string{"build.yaml", "update", "on: push\nanorak:\n  status: build2\n" + job},
				[3]string{"later.yaml", "create", "on:\n  workflow_run:\n    triggers: [build]\n" + job})
			assert.Contains(t, body, "in "+app.FullName()+": on: workflow_run waits for build, which no pipeline of this repository posts")
		})
		t.Run("ChainBackwards", func(t *testing.T) { // each file waits for the next one in name order
			body := checkAll(http.StatusOK, [3]string{"ca.yaml", "create", "on:\n  workflow_run:\n    triggers: [cb]\n" + job},
				[3]string{"cb.yaml", "create", "on:\n  workflow_run:\n    triggers: [cc]\n" + job}, [3]string{"cc.yaml", "create", "on: push\n" + job})
			assert.Contains(t, body, `"repo":"`+app.FullName()+`"`)
			testCreateFileInBranch(t, user2, ci, createFileInBranchOptions{OldBranch: "main"}, map[string]string{
				"ca.yaml": "on:\n  workflow_run:\n    triggers: [cb]\n" + job, "cb.yaml": "on:\n  workflow_run:\n    triggers: [cc]\n" + job, "cc.yaml": "on: push\n" + job,
			})
			list, err := anorak_model.ListFileTriggers(ctx, app.ID, ci.ID)
			require.NoError(t, err)
			made := map[string]bool{}
			for _, r := range list {
				made[r.File] = true
			}
			assert.True(t, made["ca.yaml"] && made["cb.yaml"] && made["cc.yaml"], "the sync makes the whole chain, as the preview said")
		})
		t.Run("Stops", func(t *testing.T) {
			s := startsIn(check("build.yaml", "delete", "", http.StatusOK))
			assert.True(t, s.Stops)
			assert.Equal(t, []*api.PipelineStartsInRepo{{Repo: app.FullName(), On: true}}, s.Repos)
		})
	})
}
