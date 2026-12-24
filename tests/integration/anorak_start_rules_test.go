// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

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
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakStartRules promotes pipelines whose files say what starts them in user2/rules-ci, which user2/rules links.
func TestAnorakStartRules(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		owner := loginUser(t, "user2")
		token := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteRepository)
		code, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "rules", AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
		require.NoError(t, err)
		if !code.UnitEnabled(ctx, unit_model.TypeActions) {
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: code.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}))
		}
		store := linkedPipelineRepo(t, user2, code)
		gitRepo, err := git.OpenRepository(ctx, store)
		require.NoError(t, err)
		defer gitRepo.Close()
		head := func(branch string) string {
			id, _ := gitRepo.GetBranchCommitID(ctx, branch)
			return id
		}
		blob := func(branch, p string) string {
			b, err := anorak_service.PipelineFileBlobID(ctx, store, head(branch), p)
			require.NoError(t, err)
			return b
		}
		save := func(files ...map[string]any) {
			branch := "main"
			if head("drafts/2") != "" {
				branch = "drafts/2"
			}
			owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+store.FullName()+"/pipelines/draft", map[string]any{"branch": branch, "files": files}), http.StatusOK)
		}
		check := func(status int) (anorak_service.ProposalCheck, map[string]any) {
			resp := owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+store.FullName()+"/pipelines/promote", map[string]any{"check": true}), status)
			var c anorak_service.ProposalCheck
			raw := map[string]any{}
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &c))
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &raw))
			return c, raw
		}
		promote := func() {
			owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+store.FullName()+"/pipelines/promote", map[string]any{"head": head("drafts/2"), "note": "x"}), http.StatusOK)
		}
		rows := func() []*anorak_model.Trigger {
			r, err := anorak_model.ListFileTriggers(ctx, code.ID, store.ID)
			require.NoError(t, err)
			return r
		}
		const job = "jobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		const build = "on:\n  push:\n    branches: [main]\n  pull_request:\n" + job

		var rule *anorak_model.Trigger
		t.Run("PromoteMakesIt", func(t *testing.T) {
			save(map[string]any{"path": "build.yaml", "op": "create", "content": build})
			c, _ := check(http.StatusOK)
			require.Len(t, c.Files, 1)
			assert.Empty(t, rows(), "nothing until promoted")
			promote()
			require.Len(t, rows(), 1)
			rule = rows()[0]
			assert.Equal(t, "build", rule.Name)
			assert.Equal(t, "build.yaml", rule.File)
			assert.True(t, rule.Enabled)
			assert.Equal(t, []string{"push", "pull_request"}, []string{rule.Events[0].Type, rule.Events[1].Type})
		})

		t.Run("NextPushRunsIt", func(t *testing.T) {
			testCreateFileInBranch(t, user2, code, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"app.txt": "x"})
			branch, err := git_model.GetBranchExisting(ctx, code.ID, "main")
			require.NoError(t, err)
			var actionRun actions_model.ActionRun
			require.Eventually(t, func() bool {
				has, err := db.GetEngine(ctx).Where("repo_id = ? AND is_scoped_run = ?", code.ID, true).Get(&actionRun)
				return err == nil && has
			}, 10*time.Second, 50*time.Millisecond)
			assert.Equal(t, "build.yaml", actionRun.WorkflowID)
			statuses, err := git_model.GetLatestCommitStatus(ctx, code.ID, branch.CommitID, db.ListOptions{})
			require.NoError(t, err)
			require.Len(t, statuses, 1)
			assert.Equal(t, "anorak/build", statuses[0].Context)
		})

		t.Run("DraftWaitsForPromote", func(t *testing.T) {
			save(map[string]any{
				"path": "build.yaml", "op": "update", "blob": blob("main", "build.yaml"),
				"content": "on:\n  push:\n    branches: [main]\n  pull_request:\n    types: [opened, labeled]\n    labels: [deploy]\nanorak:\n  status: ci\n  cancel-older: true\n" + job,
			})
			assert.Equal(t, "build", rows()[0].Name, "production keeps its rule")
			promote()
			got := rows()
			require.Len(t, got, 1)
			assert.Equal(t, rule.ID, got[0].ID)
			assert.Equal(t, "ci", got[0].Name)
			assert.True(t, got[0].CancelOlder)
			assert.Equal(t, []string{"deploy"}, got[0].Events[1].Labels, "the label filter lives in the file")
			rule = got[0]
		})

		t.Run("OnlyItsFileChangesIt", func(t *testing.T) {
			opts := anorak_service.TriggerOptionsOf(rule)
			opts.Name = "other"
			_, err := anorak_service.UpdateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, rule.ID, opts)
			var inFile *anorak_service.StartRuleInFileError
			require.ErrorAs(t, err, &inFile)
			assert.Equal(t, "this pipeline's start rule is in its file: edit on: in build.yaml", err.Error())
			require.ErrorAs(t, anorak_service.DeleteTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, rule.ID), &inFile)
			require.NoError(t, anorak_service.SetTriggerEnabled(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, rule.ID, false), "the On switch")
			require.NoError(t, anorak_service.SetTriggerEnabled(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, rule.ID, true))

			req := NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos/%s/pipelines/%d", code.FullName(), rule.ID), map[string]any{"cancel_older": false}).AddTokenAuth(token)
			assert.Contains(t, MakeRequest(t, req, http.StatusUnprocessableEntity).Body.String(), "edit on: in build.yaml")
			req = NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/%s/pipelines/%d", code.FullName(), rule.ID)).AddTokenAuth(token)
			assert.Contains(t, MakeRequest(t, req, http.StatusOK).Body.String(), `"start_rule_file":"build.yaml"`)
			assert.Equal(t, "/"+code.FullName()+"/pipelines/build.yaml/~on",
				owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/triggers/%d/edit", code.FullName(), rule.ID)), http.StatusSeeOther).Header().Get("Location"))
			assert.Equal(t, "/"+code.FullName()+"/pipelines/build.yaml/~on",
				owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/pipelines/shared/%d", code.FullName(), rule.ID)), http.StatusSeeOther).Header().Get("Location"), "an own pipeline's start rule is no use")
		})

		t.Run("RenameKeepsIt", func(t *testing.T) {
			content, err := anorak_service.ReadPipelineSource(ctx, store, head("main"), "build.yaml")
			require.NoError(t, err)
			save(map[string]any{"path": "ci/build.yaml", "op": "rename", "from": "build.yaml", "content": string(content), "blob": blob("main", "build.yaml")})
			promote()
			got := rows()
			require.Len(t, got, 1)
			assert.Equal(t, rule.ID, got[0].ID)
			assert.Equal(t, "ci/build.yaml", got[0].File)
			assert.Equal(t, [][]string{{"ci/build.yaml"}}, got[0].Stages)
		})

		t.Run("NameTaken", func(t *testing.T) {
			require.NoError(t, createOrReplaceFileInBranch(user2, store, "shared.yaml", "main", "on: workflow_call\n"+job))
			_, err := anorak_service.CreateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
				Name: "lint", CIRepoID: store.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: "shared.yaml",
				Events: []*anorak_model.EventConfig{{Type: "push"}}, Enabled: true,
			})
			require.NoError(t, err)
			save(map[string]any{"path": "lint.yaml", "op": "create", "content": "on: push\n" + job})
			_, raw := check(http.StatusUnprocessableEntity)
			assert.Contains(t, fmt.Sprint(raw["errors"]), "in "+code.FullName()+": the pipeline lint already posts anorak/lint", "anorak/lint is taken in the code repo")
			save(map[string]any{"path": "lint.yaml", "op": "update", "content": "on: push\nanorak:\n  status: lint-file\n" + job, "blob": blob("drafts/2", "lint.yaml")})
			promote()
			assert.True(t, slices.ContainsFunc(rows(), func(r *anorak_model.Trigger) bool { return r.File == "lint.yaml" && r.Name == "lint-file" }))
		})

		t.Run("MadeBeforeStartRules", func(t *testing.T) {
			require.NoError(t, createOrReplaceFileInBranch(user2, store, "old.yaml", "main", "on: workflow_call\n"+job))
			old, err := anorak_service.CreateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
				Name: "old-build", CIRepoID: store.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: "old.yaml",
				Events: []*anorak_model.EventConfig{{Type: "push"}}, Enabled: true,
			})
			require.NoError(t, err)
			require.NoError(t, createOrReplaceFileInBranch(user2, store, "old.yaml", "main", "on: push\n"+job))
			for _, r := range rows() {
				assert.NotEqual(t, "old.yaml", r.File, "the trigger made by hand keeps running it, alone")
			}
			unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: old.ID})
			require.NoError(t, anorak_service.DeleteTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, old.ID))
			owner.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/pipelines"), http.StatusOK)
			assert.True(t, slices.ContainsFunc(rows(), func(r *anorak_model.Trigger) bool { return r.File == "old.yaml" }), "with it gone, the file's own start rule takes over")
		})

		t.Run("UnchangedRuleKeepsItsProblem", func(t *testing.T) {
			const lint = "on: push\nanorak:\n  status: lint\n"
			require.NoError(t, createOrReplaceFileInBranch(user2, store, "lint2.yaml", "main", lint+job))
			save(map[string]any{"path": "lint2.yaml", "op": "update", "content": "on: pull_request\nanorak:\n  status: lint\n" + job, "blob": blob("main", "lint2.yaml")})
			_, raw := check(http.StatusUnprocessableEntity)
			assert.Contains(t, fmt.Sprint(raw["errors"]), "the pipeline lint already posts anorak/lint", "a change to the rule is held up")
			save(map[string]any{"path": "lint2.yaml", "op": "update", "content": lint + "# anorak:at 160,76\n" + job, "blob": blob("drafts/2", "lint2.yaml")})
			check(http.StatusOK) // only cards moved: the status it already couldn't post holds nothing up
			promote()
		})

		t.Run("UsedByHandUnderItsName", func(t *testing.T) {
			used := &anorak_model.Trigger{ // made before the file had a row here, such as before the link
				OwnerID: code.OwnerID, RepoID: code.ID, Name: "hand", CIRepoID: store.ID, CIRefType: anorak_model.CIRefBranch, Stages: [][]string{{"hand.yaml"}},
				Params: map[string]any{}, Events: []*anorak_model.EventConfig{{Type: "push"}}, Enabled: true, CreatedBy: user2.ID,
			}
			require.NoError(t, anorak_model.InsertTrigger(ctx, used))
			save(map[string]any{"path": "hand.yaml", "op": "create", "content": "on: push\n" + job})
			check(http.StatusOK) // the use by hand runs this file: its status is no other pipeline's
			promote()
			assert.False(t, slices.ContainsFunc(rows(), func(r *anorak_model.Trigger) bool { return r.File == "hand.yaml" }))
			require.NoError(t, anorak_service.DeleteTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, used.ID))
		})

		t.Run("HealAndRetry", func(t *testing.T) {
			require.NoError(t, createOrReplaceFileInBranch(user2, store, "chain.yaml", "main", "on:\n  workflow_run:\n    triggers: [nope]\n"+job))
			state, err := anorak_model.GetLinkSync(ctx, store.ID, code.ID)
			require.NoError(t, err)
			assert.Equal(t, head("main"), state.Commit, "a push brings rows in line even with a rule it can't apply, which its page shows")
			assert.Empty(t, state.Error)

			require.NoError(t, anorak_model.ForgetLinkSync(ctx, code.ID, store.ID))
			require.NoError(t, anorak_service.SyncStartRules(ctx, store, anorak_service.TriggerChangeBy{}, true))
			state, err = anorak_model.GetLinkSync(ctx, store.ID, code.ID)
			require.NoError(t, err)
			assert.Equal(t, []string{head("main"), ""}, []string{state.Commit, state.Error}, "a heal writes the rows as whoever linked it, still its admin")

			_, err = db.GetEngine(ctx).ID(rule.ID).Delete(new(anorak_model.Trigger)) // as if a sync were missed
			require.NoError(t, err)
			require.NoError(t, anorak_model.ForgetLinkSync(ctx, code.ID, store.ID))
			owner.MakeRequest(t, NewRequest(t, "GET", "/"+code.FullName()+"/pipelines"), http.StatusOK)
			assert.True(t, func() bool {
				for _, r := range rows() {
					if r.File == "ci/build.yaml" {
						return true
					}
				}
				return false
			}(), "the Pipelines page brought it back")
		})

		t.Run("RemovedFileLosesIt", func(t *testing.T) {
			save(map[string]any{"path": "ci/build.yaml", "op": "delete", "blob": blob("main", "ci/build.yaml")})
			promote()
			for _, r := range rows() {
				assert.NotEqual(t, "ci/build.yaml", r.File)
			}
			has, err := db.GetEngine(ctx).Exist(&anorak_model.Run{RepoID: code.ID})
			require.NoError(t, err)
			assert.True(t, has, "its runs stay")
		})

		t.Run("PipelineRepoGoes", func(t *testing.T) {
			require.NoError(t, anorak_model.DeletePipelineRowsByRepo(ctx, store.ID))
			assert.Empty(t, rows(), "its start rules go with it")
		})
	})
}
