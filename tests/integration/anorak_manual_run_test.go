// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	"gitea.dev/models/perm"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	anorak_service "gitea.dev/services/anorak"
	release_service "gitea.dev/services/release"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnorakManualRun(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		codeRepo, ciRepo, ciSHA := newAnorakRepos(t, user2, "anorak-manual", map[string]string{
			"build.yaml": "on:\n  workflow_dispatch:\n    inputs:\n      env:\n        type: choice\n        options: [dev, prod]\n        default: prod\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ${{ inputs.env }}\n",
		})
		for _, tag := range []string{"v1.0.0", "v1.2.0", "v2.0.0-rc.1"} {
			require.NoError(t, release_service.CreateNewTag(t.Context(), user2, ciRepo, "main", tag, ""))
		}
		trigger, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefNewestTag, CIRef: "v*", Pipelines: "build.yaml",
			Params: map[string]any{"env": "prod"}, Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}}}, Enabled: false,
		})
		require.NoError(t, err)
		runURL := fmt.Sprintf("/%s/triggers/%d/run", codeRepo.FullName(), trigger.ID)

		sess := loginUser(t, "user2")
		usePage := fmt.Sprintf("/%s/pipelines/shared/%d", codeRepo.FullName(), trigger.ID)
		list := sess.MakeRequest(t, NewRequest(t, "GET", usePage), http.StatusOK).Body.String()
		assert.Contains(t, list, `href="`+runURL+`"`, "one that is off can still be run by hand")
		body := sess.MakeRequest(t, NewRequest(t, "GET", runURL), http.StatusOK).Body.String()
		assert.NotContains(t, body, "Debug run", "Run now has no debug run, with or without Run by hand")
		assert.Contains(t, body, `<option value="refs/heads/main" selected>main</option>`, "the default branch is preselected")
		assert.Contains(t, body, "Runs v1.2.0, the live one", "the newest release tag, with no version to pick")
		assert.NotContains(t, body, `name="ci_ref"`)
		assert.Contains(t, body, `<option value="prod" selected>prod</option>`, "params start at the trigger's values")

		// a ci_ref posted anyway is ignored: Run now runs the live version and posts the real status
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", runURL, map[string]string{"code_ref": "refs/heads/main", "ci_ref": "v9.9.9", "params.env": "dev"}), http.StatusSeeOther)
		run := unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{RepoID: codeRepo.ID})
		assert.Equal(t, ciSHA, run.CICommitSHA)
		assert.Equal(t, map[string]any{"env": "dev"}, run.Params, "the run's params, while the trigger keeps prod")
		assert.False(t, run.Debug)
		statuses, err := git_model.GetLatestCommitStatus(t.Context(), codeRepo.ID, run.CommitSHA, db.ListOptions{})
		require.NoError(t, err)
		require.Len(t, statuses, 1)
		assert.Equal(t, "anorak/build", statuses[0].Context)
		assert.Equal(t, map[string]any{"env": "prod"}, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: trigger.ID}).Params)

		actionRun := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: codeRepo.ID})
		assert.Equal(t, run.CommitSHA, actionRun.CommitSHA)
		assert.Equal(t, user2.ID, actionRun.TriggerUserID)
		assert.Equal(t, "workflow_dispatch", string(actionRun.Event), "build.yaml declares workflow_dispatch, so it gets its inputs")
		assert.Contains(t, actionRun.EventPayload, `"inputs":{"env":"dev"}`)

		sess4 := loginUser(t, "user4") // can read the public repo, cannot write to it
		sess4.MakeRequest(t, NewRequest(t, "GET", runURL), http.StatusNotFound)
		sess4.MakeRequest(t, NewRequestWithValues(t, "POST", runURL, map[string]string{"code_ref": "refs/heads/main"}), http.StatusNotFound)

		// a writer runs it too, though it has no Run by hand: the live version, newest tag first
		user5 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), codeRepo, user5, perm.AccessModeWrite))
		sess5 := loginUser(t, "user5")
		assert.Contains(t, sess5.MakeRequest(t, NewRequest(t, "GET", usePage), http.StatusOK).Body.String(), `href="`+runURL+`"`)
		testCreateFileInBranch(t, user2, ciRepo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"notes.txt": "x"})
		require.NoError(t, release_service.CreateNewTag(t.Context(), user2, ciRepo, "main", "v1.3.0", ""))
		newest, err := anorak_service.ResolveCIRef(t.Context(), ciRepo, anorak_model.CIRefNewestTag, "v*")
		require.NoError(t, err)
		require.NotEqual(t, ciSHA, newest)
		sess5.MakeRequest(t, NewRequestWithValues(t, "POST", runURL, map[string]string{"code_ref": "refs/heads/main", "ci_ref": "v1.0.0"}), http.StatusSeeOther)
		run = unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{RepoID: codeRepo.ID, TriggerUserID: user5.ID})
		assert.Equal(t, []any{newest, false}, []any{run.CICommitSHA, run.Debug}, "never older CI files, so never a debug status")
		sess5.MakeRequest(t, NewRequestWithValues(t, "POST", runURL, map[string]string{"code_ref": "refs/heads/main"}), http.StatusSeeOther)

		unittest.AssertCount(t, &anorak_model.TriggerHistory{TriggerID: trigger.ID, Action: anorak_model.TriggerHistoryRun}, 3)
		historyURL := fmt.Sprintf("/%s/triggers/%d/history", codeRepo.FullName(), trigger.ID)
		assert.Contains(t, list, `&#34;activity_link&#34;:&#34;`+historyURL+`&#34;`, "This repo links its Activity")
		body = sess.MakeRequest(t, NewRequest(t, "GET", historyURL), http.StatusOK).Body.String()
		for _, want := range []string{"created it", "started run", "prod&#34;", ciRepo.FullName()} {
			assert.Contains(t, body, want)
		}
		body = sess4.MakeRequest(t, NewRequest(t, "GET", historyURL), http.StatusOK).Body.String()
		assert.Contains(t, body, "created it", "a code reader sees the history")
		assert.NotContains(t, body, "prod&#34;", "but not param values, as the Triggers page hides them")
		require.NoError(t, anorak_model.UnmarkPipelineRepo(t.Context(), ciRepo.ID))
		assert.NotContains(t, sess.MakeRequest(t, NewRequest(t, "GET", historyURL), http.StatusOK).Body.String(), ciRepo.FullName(),
			"nor a pipeline repo the repo may no longer use")

		// an own pipeline whose workflow_dispatch has inputs keeps them through an edit of what starts it and a save
		store := linkedPipelineRepo(t, user2, codeRepo)
		deploy := "on:\n  push:\n    branches: [main]\n  workflow_dispatch:\n    inputs:\n      env:\n        type: choice\n        options: [dev, prod]\n        default: prod\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ${{ inputs.env }}\n"
		edited, err := anorak_service.ApplyOnEditsTo(pipeline.PipelineOn, []byte(deploy), []anorak_service.OnEditOp{{Op: "remove_event", Event: "push"}})
		require.NoError(t, err)
		assert.Contains(t, string(edited), "workflow_dispatch:\n    inputs:\n      env:")
		require.NoError(t, createOrReplaceFileInBranch(user2, store, "deploy.yaml", "main", string(edited)))
		rows, err := anorak_model.ListFileTriggers(t.Context(), codeRepo.ID, store.ID)
		require.NoError(t, err)
		require.Len(t, rows, 1, "no event shows, and ▶ Run now still runs it")
		deployRun := fmt.Sprintf("/%s/triggers/%d/run", codeRepo.FullName(), rows[0].ID)
		assert.Contains(t, sess5.MakeRequest(t, NewRequest(t, "GET", deployRun), http.StatusOK).Body.String(), `<option value="prod" selected>prod</option>`)
		sess5.MakeRequest(t, NewRequestWithValues(t, "POST", deployRun, map[string]string{"code_ref": "refs/heads/main", "params.env": "dev"}), http.StatusSeeOther)
		run = unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{RepoID: codeRepo.ID, TriggerID: rows[0].ID})
		assert.False(t, run.Debug)
		actionRun = unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: codeRepo.ID, WorkflowID: "deploy.yaml"})
		assert.Equal(t, "workflow_dispatch", string(actionRun.Event))
		assert.Contains(t, actionRun.EventPayload, `"inputs":{"env":"dev"}`)
	})
}
