// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakRunsHere runs a pipeline of the shared pipeline repo user2/pipes in pipes itself, by its file's runs-here,
// while user2/app keeps using it.
func TestAnorakRunsHere(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		owner := loginUser(t, "user2")
		newRepo := func(name string) *repo_model.Repository {
			r, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: name, AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
			require.NoError(t, err)
			if !r.UnitEnabled(ctx, unit_model.TypeActions) {
				require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: r.ID, Type: unit_model.TypeActions, Config: &repo_model.ActionsConfig{}}))
			}
			return r
		}
		pipes, app := newRepo("pipes"), newRepo("app")
		dormant := &anorak_model.Trigger{ // made before pipes became a pipeline repo: it never runs there
			OwnerID: user2.ID, RepoID: pipes.ID, CreatedBy: user2.ID, Name: "old", CIRepoID: pipes.ID, CIRefType: anorak_model.CIRefBranch,
			Stages: [][]string{{"triage.yaml"}}, Enabled: true, Events: []*anorak_model.EventConfig{{Type: "issues", ActivityTypes: []string{"opened"}}},
		}
		require.NoError(t, anorak_model.InsertTrigger(ctx, dormant))
		require.NoError(t, anorak_service.SetPipelineRepo(ctx, pipes, true))

		gitRepo, err := git.OpenRepository(ctx, pipes)
		require.NoError(t, err)
		defer gitRepo.Close()
		head := func(branch string) string {
			id, _ := gitRepo.GetBranchCommitID(ctx, branch)
			return id
		}
		save := func(files ...map[string]any) {
			branch := "main"
			if head("drafts/2") != "" {
				branch = "drafts/2"
			}
			owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+pipes.FullName()+"/pipelines/draft", map[string]any{"branch": branch, "files": files}), http.StatusOK)
		}
		check := func() anorak_service.ProposalCheck {
			resp := owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+pipes.FullName()+"/pipelines/promote", map[string]any{"check": true}), http.StatusOK)
			var c anorak_service.ProposalCheck
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &c))
			return c
		}
		promote := func() {
			owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+pipes.FullName()+"/pipelines/promote", map[string]any{"head": head("drafts/2"), "note": "x"}), http.StatusOK)
		}
		rows := func() []*anorak_model.Trigger {
			r, err := anorak_model.ListFileTriggers(ctx, pipes.ID, pipes.ID)
			require.NoError(t, err)
			return r
		}
		runsOf := func(repoID, triggerID int64) []*anorak_model.Run {
			var runs []*anorak_model.Run
			require.NoError(t, db.GetEngine(ctx).Where("repo_id = ? AND trigger_id = ?", repoID, triggerID).Asc("id").Find(&runs))
			return runs
		}
		const job = "jobs:\n  triage:\n    runs-on: x\n    steps:\n      - run: echo triage\n"
		const on = "on:\n  push:\n  issues:\n    types: [opened]\n  schedule:\n    - cron: \"0 2 * * *\"\n  workflow_call:\n"

		var rule *anorak_model.Trigger
		t.Run("PromoteMakesIt", func(t *testing.T) {
			save(map[string]any{"path": "triage.yaml", "op": "create", "content": on + "anorak:\n  runs-here: true\n" + job},
				map[string]any{"path": "shared.yaml", "op": "create", "content": on + job})
			c := check()
			require.Len(t, c.Files, 2)
			for _, f := range c.Files {
				if f.Path == "triage.yaml" {
					require.NotNil(t, f.StartsOn)
					assert.Equal(t, "on", f.StartsOn.RunsHere)
				} else {
					assert.Nil(t, f.StartsOn, "a file that doesn't run here only suggests its on:")
				}
			}
			assert.Empty(t, rows())
			promote()
			require.Len(t, rows(), 1)
			rule = rows()[0]
			assert.Equal(t, "triage", rule.Name)
			assert.Equal(t, "triage.yaml", rule.File)
		})

		t.Run("PromotePushRunsIt", func(t *testing.T) {
			require.NotNil(t, rule, "PromoteMakesIt failed")
			require.Eventually(t, func() bool { return len(runsOf(pipes.ID, rule.ID)) == 1 }, 10*time.Second, 50*time.Millisecond)
			run := runsOf(pipes.ID, rule.ID)[0]
			assert.Equal(t, "push", run.TriggerEvent)
			assert.Equal(t, pipes.ID, run.CIRepoID)
			var actionRun actions_model.ActionRun
			require.Eventually(t, func() bool {
				has, err := db.GetEngine(ctx).Where("repo_id = ? AND workflow_repo_id = ? AND is_scoped_run = ?", pipes.ID, pipes.ID, true).Get(&actionRun)
				return err == nil && has
			}, 10*time.Second, 50*time.Millisecond)
			assert.Equal(t, "triage.yaml", actionRun.WorkflowID)
		})

		var use *anorak_model.Trigger
		t.Run("IssueRunsItAndTheUse", func(t *testing.T) {
			require.NotNil(t, rule, "PromoteMakesIt failed")
			use, err = anorak_service.CreateTrigger(ctx, app, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
				Name: "triage", CIRepoID: pipes.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: "triage.yaml", Params: map[string]any{}, Enabled: true,
				Events: []*anorak_model.EventConfig{{Type: "issues", ActivityTypes: []string{"opened"}}},
			})
			require.NoError(t, err)
			testNewIssue(t, owner, "user2", "pipes", "tidy me", "x")
			testNewIssue(t, owner, "user2", "app", "tidy me too", "x")
			require.Eventually(t, func() bool { return len(runsOf(pipes.ID, rule.ID)) == 2 && len(runsOf(app.ID, use.ID)) == 1 }, 10*time.Second, 50*time.Millisecond)
			assert.Equal(t, "issues", runsOf(pipes.ID, rule.ID)[1].TriggerEvent)
			assert.Empty(t, runsOf(pipes.ID, dormant.ID), "a trigger pipes had before it became a pipeline repo stays dormant")
		})

		t.Run("ScheduleRunsIt", func(t *testing.T) {
			require.NotNil(t, rule, "PromoteMakesIt failed")
			ok, err := anorak_model.MoveScheduleNext(ctx, rule, timeutil.TimeStamp(time.Now().Add(-time.Minute).Unix()))
			require.NoError(t, err)
			require.True(t, ok)
			require.NoError(t, anorak_service.StartScheduledTriggers(ctx))
			runs := runsOf(pipes.ID, rule.ID)
			require.Len(t, runs, 3)
			assert.Equal(t, "schedule", runs[2].TriggerEvent)
		})

		t.Run("PagesOpenOnlyForIt", func(t *testing.T) {
			require.NotNil(t, rule, "PromoteMakesIt failed")
			run := runsOf(pipes.ID, rule.ID)[0]
			link, ok, err := anorak_service.RunActionLink(ctx, pipes, run)
			require.NoError(t, err)
			require.True(t, ok)
			resp := owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/triggers/runs/%d", pipes.FullName(), run.ID)), http.StatusSeeOther)
			assert.Equal(t, link, resp.Header().Get("Location"), "its status link opens its Actions run")
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/triggers/%d/history", pipes.FullName(), rule.ID)), http.StatusOK)
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/triggers/%d/history", pipes.FullName(), dormant.ID)), http.StatusNotFound)
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/triggers/%d/run", pipes.FullName(), dormant.ID)), http.StatusNotFound)
			old := &anorak_model.Run{OwnerID: user2.ID, RepoID: pipes.ID, TriggerID: dormant.ID, TriggerName: "old", CIRepoID: pipes.ID, PipelinePath: "triage.yaml", Status: anorak_model.RunSuccess, Ref: "refs/heads/main", TriggerEvent: "issues"}
			require.NoError(t, anorak_model.InsertRun(ctx, old))
			owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/triggers/runs/%d", pipes.FullName(), old.ID)), http.StatusNotFound)
			_, err = anorak_service.StartManualRun(ctx, pipes, anorak_service.TriggerChangeBy{Doer: user2}, dormant, anorak_service.ManualRunOptions{CodeRef: git.RefNameFromBranch("main")})
			assert.ErrorIs(t, err, util.ErrNotExist, "nor run by hand any other way")
			owner.MakeRequest(t, NewRequest(t, "GET", "/"+pipes.FullName()+"/triggers"), http.StatusNotFound)
			resp = owner.MakeRequest(t, NewRequest(t, "GET", "/"+pipes.FullName()+"/pipelines/runs"), http.StatusOK)
			assert.Contains(t, resp.Body.String(), link, "its runs show on its Runs page")
		})

		t.Run("OffRemovesIt", func(t *testing.T) {
			require.NotNil(t, rule, "PromoteMakesIt failed")
			blob, err := anorak_service.PipelineFileBlobID(ctx, pipes, head("main"), "triage.yaml")
			require.NoError(t, err)
			save(map[string]any{"path": "triage.yaml", "op": "update", "blob": blob, "content": on + job})
			testNewIssue(t, owner, "user2", "app", "after the draft", "x") // its run comes after the draft push's events
			require.Eventually(t, func() bool { return len(runsOf(app.ID, use.ID)) == 2 }, 10*time.Second, 50*time.Millisecond)
			assert.Len(t, runsOf(pipes.ID, rule.ID), 3, "saving a draft starts nothing, though the rule runs on every push")
			c := check()
			require.Len(t, c.Files, 1)
			require.NotNil(t, c.Files[0].StartsOn)
			assert.Equal(t, "off", c.Files[0].StartsOn.RunsHere)
			promote()
			assert.Empty(t, rows())
			testNewIssue(t, owner, "user2", "app", "still used", "x")
			require.Eventually(t, func() bool { return len(runsOf(app.ID, use.ID)) == 3 }, 10*time.Second, 50*time.Millisecond)
			assert.Len(t, runsOf(pipes.ID, rule.ID), 3, "neither the draft's push and pull request nor the promote started it")
		})
	})
}
