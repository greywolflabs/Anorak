// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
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
	git_model "gitea.dev/models/git"
	perm_model "gitea.dev/models/perm"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	actions_service "gitea.dev/services/actions"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/builtin"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakNodeTest tests one node of a run with its unsaved changes: only that node runs, as the tester, with the
// needs the run gave it, and nothing of the run or the commit's statuses changes.
func TestAnorakNodeTest(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		defer test.MockVariableValue(&builtin.PollInterval, 50*time.Millisecond)()
		defer builtin.RegisterExecutor(pipeline.KindAgent, &testExecutor{release: make(chan struct{})})()
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		tester := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		ciOnly := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
		reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 8})
		const file = "pipelines/review.yaml"
		pipelineWith := func(review string) string {
			return "on: workflow_call\njobs:\n  test:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with: {prompt: \"81.4\"}\n" +
				"  review:\n    needs: test\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n        with:\n          " + review + "\n"
		}
		codeRepo, ciRepo, ciSHA := newAnorakRepos(t, user2, "nodetest", map[string]string{file: pipelineWith("prompt: coverage ${{ needs.test.outputs.seen }} v1\n          when-no-starter: user2")})
		require.NoError(t, repo_service.MakeRepoPrivate(ctx, codeRepo, true))
		require.NoError(t, repo_service.MakeRepoPrivate(ctx, ciRepo, true))
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, codeRepo, tester, perm_model.AccessModeAdmin))
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ciRepo, tester, perm_model.AccessModeWrite))
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ciRepo, ciOnly, perm_model.AccessModeRead))
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ciRepo, reader, perm_model.AccessModeRead))
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, codeRepo, reader, perm_model.AccessModeRead))

		trigger, err := anorak_service.CreateTrigger(ctx, codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "review", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: file,
			Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}}, Enabled: true, // a manual run, not a debug run, so the node page shows it
		})
		require.NoError(t, err)
		src, err := anorak_service.StartManualRun(ctx, codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, trigger, anorak_service.ManualRunOptions{CodeRef: git.RefNameFromBranch("main")})
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			r, err := anorak_model.GetRun(ctx, src.ID)
			return err == nil && r.Status == anorak_model.RunSuccess
		}, 20*time.Second, 50*time.Millisecond, "the source run succeeds")
		srcAction, err := anorak_service.RunActionRun(ctx, src)
		require.NoError(t, err)
		statuses := func() int64 {
			n, err := db.GetEngine(ctx).Where("repo_id = ?", codeRepo.ID).Count(new(git_model.CommitStatus))
			require.NoError(t, err)
			return n
		}
		require.Eventually(t, func() bool { // the run's success status is posted just after the run ends
			n, err := db.GetEngine(ctx).Where("repo_id = ? AND state = ?", codeRepo.ID, commitstatus.CommitStatusSuccess).Count(new(git_model.CommitStatus))
			return err == nil && n > 0
		}, 10*time.Second, 50*time.Millisecond)
		statusesBefore := statuses()

		testLink := "/" + ciRepo.FullName() + "/pipelines/node/test"
		body := func(review string) map[string]any {
			return map[string]any{
				"ref_type": "branch", "ref": "main", "commit": ciSHA, "file": file, "node": "review", "run": src.ID, "kind": "node",
				"drafts": map[string]any{file: map[string]any{"op": "update", "content": pipelineWith(review)}},
			}
		}
		start := func(review string) (*anorak_model.NodeTest, *actions_model.ActionRun) {
			resp := loginUser(t, tester.Name).MakeRequest(t, NewRequestWithJSON(t, "POST", testLink, body(review)), http.StatusOK)
			out := DecodeJSON(t, resp, &struct {
				TestID int64  `json:"test_id"`
				URL    string `json:"url"`
			}{})
			assert.True(t, strings.HasSuffix(out.URL, "&test="+strconv.FormatInt(out.TestID, 10)), "the answer opens the node page on the test")
			nt, err := anorak_model.GetNodeTest(ctx, out.TestID)
			require.NoError(t, err)
			return nt, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: nt.ActionRunID})
		}

		first, firstRun := start("prompt: coverage ${{ needs.test.outputs.seen }} v2\n          wait: \"true\"")
		builtinTaskOf(t, firstRun, "review") // running, held by wait
		def, err := anorak_service.ReadNodeDefinition(ctx, ciRepo, ciSHA, file, "review")
		require.NoError(t, err)
		require.NoError(t, anorak_model.SaveNodeRunAsOK(ctx, &anorak_model.NodeRunAsOK{
			OwnerID: user2.ID, CIRepoID: ciRepo.ID, File: file, Node: "review", UserID: user2.ID,
			RefType: anorak_model.RunAsOnBranch, Ref: "main", Hash: def.Hash,
		})) // user2's OK is for the commit, not for the tester's unsaved changes
		second, secondRun := start("prompt: coverage ${{ needs.test.outputs.seen }} v2\n          when-no-starter: user2")
		waitRun(t, firstRun, actions_model.StatusCancelled)
		waitRun(t, secondRun, actions_model.StatusSuccess)
		assert.True(t, first.Drafted)

		jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, secondRun)
		require.NoError(t, err)
		require.Len(t, jobs, 1, "only the tested node runs")
		assert.Equal(t, "review", jobs[0].JobID)
		assert.Contains(t, taskLogText(t, jobs[0].TaskID), "prompt: coverage 81.4 v2", "the changed prompt sees the source run's needs")
		assert.Equal(t, tester.ID, secondRun.TriggerUserID)
		assert.Equal(t, ciSHA, secondRun.WorkflowCommitSHA)
		assert.Equal(t, srcAction.Event, secondRun.Event)
		assert.Equal(t, srcAction.CommitSHA, secondRun.CommitSHA)
		assert.Equal(t, "Test of review · pinned from run #"+strconv.FormatInt(src.ID, 10), secondRun.Title)
		actor, err := anorak_service.NodeActor(ctx, secondRun, file, "review")
		require.NoError(t, err)
		assert.Equal(t, tester.Name, actor.Name, "it runs as the tester")
		unattended := *secondRun
		unattended.ApprovedBy, unattended.TriggerUserID = 0, user_model.ActionsUserID
		_, err = anorak_service.NodeActor(ctx, &unattended, file, "review")
		assert.EqualError(t, err, "A node test runs only as the person testing it, never with someone else's Run as OK", "a test never falls back to anyone's OK")
		_, linked, err := anorak_service.RunOfActionRun(ctx, secondRun)
		require.NoError(t, err)
		assert.False(t, linked, "a test is no run of the file")
		secondRun = unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: secondRun.ID})
		_, err = actions_service.RerunWorkflowRunJobs(ctx, codeRepo, secondRun, tester, jobs)
		assert.ErrorContains(t, err, "a pipeline repository's files run only from triggers", "Test again is the button, not Re-run")
		assert.Equal(t, anorak_model.RunSuccess, unittest.AssertExistsAndLoadBean(t, &anorak_model.Run{ID: src.ID}).Status)
		assert.Equal(t, 1, unittest.GetCount(t, &anorak_model.Run{TriggerID: trigger.ID}))
		assert.Equal(t, statusesBefore, statuses(), "no commit status changes or appears")

		view, err := anorak_service.GetNodeTestView(ctx, tester, ciRepo, second.ID, file, "review")
		require.NoError(t, err)
		require.NotNil(t, view.NodeRun)
		assert.Contains(t, view.NodeRun.Input, `"needs.test.outputs.seen": "81.4"`)
		assert.Contains(t, view.NodeRun.Output, `"seen": "coverage 81.4 v2"`)
		assert.Contains(t, view.Pinned, `"needs.test.result": "success"`)
		page := "/" + ciRepo.FullName() + "/pipelines/" + file + "/review?test=" + strconv.FormatInt(second.ID, 10)
		loginUser(t, tester.Name).MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK)
		loginUser(t, user2.Name).MakeRequest(t, NewRequest(t, "GET", page), http.StatusNotFound) // only the tester sees it
		panel := "/" + ciRepo.FullName() + "/pipelines/node/test/" + strconv.FormatInt(second.ID, 10) + "?ref_type=branch&ref=main&file=" + url.QueryEscape(file) + "&node=review"
		doc := NewHTMLParser(t, loginUser(t, tester.Name).MakeRequest(t, NewRequest(t, "GET", panel), http.StatusOK).Body)
		assert.Contains(t, doc.Find("[data-pb-side-status]").Text(), "pinned from")
		assert.Equal(t, 0, doc.Find("[data-pb-side-refresh]").Length(), "a done test stops refreshing")

		upto := body("prompt: coverage ${{ needs.test.outputs.seen }} v3")
		upto["kind"], upto["step"] = anorak_model.NodeTestUpTo, 0
		uptoResp := loginUser(t, tester.Name).MakeRequest(t, NewRequestWithJSON(t, "POST", testLink, upto), http.StatusOK)
		uptoID := DecodeJSON(t, uptoResp, &struct {
			TestID int64 `json:"test_id"`
		}{}).TestID
		uptoTest, err := anorak_model.GetNodeTest(ctx, uptoID)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.NodeTestUpTo, uptoTest.Kind)
		panel = "/" + ciRepo.FullName() + "/pipelines/node/test/" + strconv.FormatInt(uptoID, 10) + "?ref_type=branch&ref=main&file=" + url.QueryEscape(file) + "&node=review"
		doc = NewHTMLParser(t, loginUser(t, tester.Name).MakeRequest(t, NewRequest(t, "GET", panel), http.StatusOK).Body)
		assert.Contains(t, doc.Find("[data-pb-side-status]").Text(), "Test up to step 1")
		assert.Contains(t, doc.Find("[data-pb-test-panel]").Text(), "Unsaved changes were tested")
		loginUser(t, user2.Name).MakeRequest(t, NewRequest(t, "GET", panel), http.StatusNotFound)
		nodePage := "/" + ciRepo.FullName() + "/pipelines/" + file + "/review"
		doc = NewHTMLParser(t, loginUser(t, tester.Name).MakeRequest(t, NewRequest(t, "GET", nodePage), http.StatusOK).Body)
		assert.Equal(t, strconv.FormatInt(src.ID, 10), doc.Find("[data-pb-test]").AttrOr("data-run", ""), "the tester may test with the panel's run")
		doc = NewHTMLParser(t, loginUser(t, reader.Name).MakeRequest(t, NewRequest(t, "GET", nodePage), http.StatusOK).Body)
		assert.Equal(t, 0, doc.Find("[data-pb-test]").Length())
		assert.Contains(t, doc.Find("span[data-tooltip-content*='write access to the code']:has(button[disabled])").AttrOr("data-tooltip-content", ""), "You can't run review: that needs write access to the code")

		loginUser(t, ciOnly.Name).MakeRequest(t, NewRequestWithJSON(t, "POST", testLink, body("prompt: x")), http.StatusNotFound)
		resp := loginUser(t, reader.Name).MakeRequest(t, NewRequestWithJSON(t, "POST", testLink, body("prompt: x")), http.StatusForbidden)
		assert.Contains(t, resp.Body.String(), "run review: that needs write access to the code")
		check, err := anorak_service.CanTestNode(ctx, reader, &pipeline.Node{ID: "review", Kind: pipeline.KindAgent}, src)
		require.NoError(t, err)
		assert.Equal(t, anorak_service.NodeTestCheck{Off: anorak_service.NodeTestOffNoRight, Name: "review"}, check)

		// the same over the API: the file as the ref has it, never unsaved changes
		apiTests := "/api/v1/repos/" + ciRepo.FullName() + "/pipelines/node-tests"
		apiBody := func(commit string) map[string]any {
			return map[string]any{"ref_type": "branch", "ref": "main", "commit": commit, "file": file, "node": "review", "run": src.ID}
		}
		testerToken := getUserToken(t, tester.Name, auth_model.AccessTokenScopeWriteRepository)
		started := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", apiTests, apiBody(ciSHA)).AddTokenAuth(testerToken), http.StatusCreated), &api.NodeTest{})
		assert.Equal(t, []any{"review", file, "node", codeRepo.FullName(), ciSHA, src.ID}, []any{started.Node, started.File, started.Kind, started.Repo, started.CISHA, started.SourceRun})
		waitRun(t, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: started.ActionRunID}), actions_model.StatusSuccess)
		read := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d", apiTests, started.ID)).AddTokenAuth(testerToken), http.StatusOK), &api.NodeTest{})
		assert.Equal(t, "success", read.Status)
		require.Len(t, read.Jobs, 1)
		assert.Equal(t, "review", read.Jobs[0].Name)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.NodeTest{ID: started.ID}).Drafted)
		MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/%d", apiTests, started.ID)).AddTokenAuth(getUserToken(t, user2.Name, auth_model.AccessTokenScopeReadRepository)), http.StatusNotFound) // only the tester's
		resp = MakeRequest(t, NewRequestWithJSON(t, "POST", apiTests, apiBody(ciSHA)).AddTokenAuth(getUserToken(t, reader.Name, auth_model.AccessTokenScopeWriteRepository)), http.StatusForbidden)
		assert.Contains(t, resp.Body.String(), "run review: that needs write access to the code")
		resp = MakeRequest(t, NewRequestWithJSON(t, "POST", apiTests, apiBody(strings.Repeat("0", len(ciSHA)))).AddTokenAuth(testerToken), http.StatusUnprocessableEntity)
		assert.Contains(t, resp.Body.String(), "moved since")
	})
}
