// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentMergeAll: Merge all merges a task's pull requests across repos in the order set, refuses a stale
// click, checks every pull request before merging any, stops on a retarget between its check and its merge, resumes
// after a crash between a merge and its event, and a stop part way leaves the rest to a new run.
func TestAnorakAgentMergeAll(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		_, err := db.GetEngine(ctx).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
		require.NoError(t, err)
		home := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
		owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		driver := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5}) // writes home, can't see the added repos
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, home, driver, perm_model.AccessModeWrite))
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, home, other, perm_model.AccessModeWrite))
		added := map[string]*repo_model.Repository{}
		for _, name := range []string{"billing", "web"} {
			r, err := repo_service.CreateRepository(ctx, owner, owner, repo_service.CreateRepoOptions{Name: name, AutoInit: true, Readme: "Default", IsPrivate: true})
			require.NoError(t, err)
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: r.ID, Type: unit_model.TypeAgents}))
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, r, driver, perm_model.AccessModeWrite))
			added[name] = r
		}
		billing, web := added["billing"], added["web"]
		conn := connectAnorakEngine(t, home.ID, driver.ID)
		runner, _, err := db.GetByID[anorak_model.AgentRunner](ctx, conn.RunnerID)
		require.NoError(t, err)
		runner.Capabilities.Extensions = append(runner.Capabilities.Extensions, agent.ExtensionAddedRepos)
		_, err = db.GetEngine(ctx).ID(runner.ID).Cols("capabilities").Update(runner)
		require.NoError(t, err)
		token := getUserToken(t, driver.Name, auth_model.AccessTokenScopeWriteRepository)
		otherToken := getUserToken(t, other.Name, auth_model.AccessTokenScopeWriteRepository)
		ownerToken := getUserToken(t, owner.Name, auth_model.AccessTokenScopeWriteRepository)

		created := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/agents/tasks", &api.CreateAgentTaskOption{
			Title: "Add refunds", BaseBranch: "master", Engine: "claude", Text: "build it", Mode: "build",
			Repos: []api.AgentTaskRepoOption{{Repo: "user2/billing"}, {Repo: "user2/web"}},
		}).AddTokenAuth(token).SetHeader("Idempotency-Key", uuid.NewString()), http.StatusCreated), &api.AgentCommandResult{})
		index := created.Index
		taskNow := func() *anorak_model.AgentTask {
			t.Helper()
			task, _, err := anorak_model.GetAgentTask(ctx, home.ID, index)
			require.NoError(t, err)
			return task
		}
		task := taskNow()
		row := func(r *repo_model.Repository) *anorak_model.AgentTaskRepo {
			t.Helper()
			got, has, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, r.ID)
			require.NoError(t, err)
			require.True(t, has, "the row of %s", r.Name)
			return got
		}
		attempt, gen, _, err := anorak_service.GrantLease(ctx, home, index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		checkpoint := func(sha string) {
			t.Helper()
			b, err := json.Marshal(agent.Checkpoint{SHA: sha, Branch: task.Branch})
			require.NoError(t, err)
			_, err = anorak_service.IngestRunnerBatch(ctx, home, index, conn.RunnerID, attempt, gen, []anorak_service.RunnerEvent{{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindCheckpoint, Turn: taskNow().TurnID, Data: b}})
			require.NoError(t, err)
		}
		checkpoint(task.BranchSHA)

		// the order: every repo once, home included; from the API by the driver alone, from the agent by name
		taskPath := fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d", index)
		setOrder := func(tok string, order []int64, status int) *api.AgentError {
			t.Helper()
			resp := MakeRequest(t, NewRequestWithJSON(t, "PUT", taskPath+"/merge-order", api.AgentMergeOrderOption{Order: order}).AddTokenAuth(tok).SetHeader("Idempotency-Key", uuid.NewString()), status)
			if status == http.StatusOK {
				return nil
			}
			return DecodeJSON(t, resp, &api.AgentError{})
		}
		gitOf := func(tok string) *api.AgentGitMergeAll {
			t.Helper()
			g := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", taskPath+"/git").AddTokenAuth(tok), http.StatusOK), &api.AgentTaskGit{})
			require.NotNil(t, g.MergeAll)
			return g.MergeAll
		}
		refused := setOrder(token, []int64{web.ID, home.ID}, http.StatusUnprocessableEntity)
		assert.Equal(t, "invalid", refused.Error)
		assert.Equal(t, []any{float64(home.ID), float64(billing.ID), float64(web.ID)}, refused.Current["order"], "home first, then the repos as added")
		setOrder(otherToken, []int64{web.ID, billing.ID, home.ID}, http.StatusForbidden)
		setOrder(token, []int64{web.ID, billing.ID, home.ID}, http.StatusOK)
		assert.Equal(t, []int64{web.ID, billing.ID, home.ID}, gitOf(token).Order)
		driverWeb, otherWeb := loginUser(t, driver.Name), loginUser(t, other.Name)
		pagePath := fmt.Sprintf("/user2/repo1/agents/%d", index)
		webPost := func(s *TestSession, path string, body any, status int) {
			t.Helper()
			s.MakeRequest(t, NewRequestWithJSON(t, "POST", pagePath+path, body).SetHeader("Idempotency-Key", uuid.NewString()), status)
		}
		webPost(otherWeb, "/merge-order", api.AgentMergeOrderOption{Order: []int64{billing.ID, web.ID, home.ID}}, http.StatusForbidden)
		webPost(driverWeb, "/merge-order", api.AgentMergeOrderOption{Order: []int64{billing.ID, web.ID, home.ID}}, http.StatusOK)
		mine, theirs := gitOf(token), gitOf(otherToken)
		assert.Equal(t, []any{[]int64{billing.ID, web.ID, home.ID}, true, true}, []any{mine.Order, mine.Complete, mine.MayReorder})
		assert.Equal(t, []any{false, false}, []any{theirs.Complete, theirs.MayReorder}, "a reader who sees some of the repos sees no count and drags nothing")
		_, err = anorak_service.AgentLeaseSetMergeOrder(ctx, runner, attempt, gen, agent.MergeOrderSet{Repos: []string{"user2/billing", "user2/nope", "user2/repo1"}})
		var agentErr *anorak_service.AgentError
		require.ErrorAs(t, err, &agentErr)
		assert.Equal(t, "invalid", agentErr.Code)
		assert.Contains(t, agentErr.Msg, "user2/billing, user2/web, user2/repo1", "the agent is told the names to use")
		set, err := anorak_service.AgentLeaseSetMergeOrder(ctx, runner, attempt, gen, agent.MergeOrderSet{Repos: []string{"User2/Billing", "user2/web", "user2/repo1"}})
		require.NoError(t, err)
		assert.Equal(t, []string{"user2/billing", "user2/web", "user2/repo1"}, set.Repos)
		assert.Equal(t, []int64{billing.ID, web.ID, home.ID}, gitOf(token).Order)

		commit := func(repo, branch, file string) string {
			t.Helper()
			f := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/%s/contents/%s", repo, file), api.CreateFileOptions{
				FileOptions: api.FileOptions{BranchName: branch, Message: "add " + file}, ContentBase64: "cmVmdW5kcw==",
			}).AddTokenAuth(token), http.StatusCreated), &api.FileResponse{})
			return f.Commit.SHA
		}
		checkpoint(commit("repo1", task.Branch, "refunds.txt"))
		commit("billing", row(billing).Branch, "refunds.txt")
		require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))
		open := func() {
			t.Helper()
			MakeRequest(t, NewRequestWithJSON(t, "POST", taskPath+"/pull", api.AgentOpenPROption{}).AddTokenAuth(token).SetHeader("Idempotency-Key", uuid.NewString()), http.StatusOK)
			require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))
		}
		click := func(tok string, opt *api.AgentMergeAllOption, status int) *api.AgentError {
			t.Helper()
			resp := MakeRequest(t, NewRequestWithJSON(t, "POST", taskPath+"/merge-all", opt).AddTokenAuth(tok).SetHeader("Idempotency-Key", uuid.NewString()), status)
			if status == http.StatusOK {
				assert.NotEmpty(t, DecodeJSON(t, resp, &api.AgentCommandResult{}).Run)
				return nil
			}
			return DecodeJSON(t, resp, &api.AgentError{})
		}
		settled := func() *anorak_model.AgentTask {
			t.Helper()
			var got *anorak_model.AgentTask
			require.Eventually(t, func() bool {
				got = taskNow()
				return got.MergeState != agent.MergeRunning
			}, 30*time.Second, 20*time.Millisecond)
			return got
		}
		pullOf := func(r *repo_model.Repository) *issues_model.PullRequest {
			t.Helper()
			n := taskNow().PRIndex
			if r.ID != home.ID {
				n = row(r).PRIndex
			}
			pr, err := issues_model.GetPullRequestByIndex(ctx, r.ID, n)
			require.NoError(t, err)
			return pr
		}
		mergedEvents := func() map[int64][]agent.RepoPRMerged {
			t.Helper()
			events, _, err := anorak_service.ListAgentEvents(ctx, home, index, 0, 1000)
			require.NoError(t, err)
			out := map[int64][]agent.RepoPRMerged{}
			for _, e := range events {
				if e.Kind == agent.KindRepoPRMerged {
					var d agent.RepoPRMerged
					require.NoError(t, json.Unmarshal(e.Data, &d))
					out[d.RepoID] = append(out[d.RepoID], d)
				}
			}
			return out
		}

		// web has work but no pull request: nothing runs
		open()
		webHead := commit("web", row(web).Branch, "refunds.txt")
		require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))
		refused = click(token, &api.AgentMergeAllOption{}, http.StatusConflict)
		assert.Equal(t, []any{"incomplete", "user2/web"}, []any{refused.Error, refused.Current["repo"]})
		open()

		// one who can't see every repo can't merge them, and sees only home's part
		refused = click(otherToken, &api.AgentMergeAllOption{}, http.StatusForbidden)
		assert.Equal(t, "no_permission", refused.Error)
		seen := gitOf(otherToken)
		assert.Equal(t, []int64{home.ID}, seen.Order)
		assert.Nil(t, seen.Next)

		// a click that saw an older head is refused with what stands now
		next := gitOf(token).Next
		require.NotNil(t, next)
		assert.Equal(t, []int64{billing.ID, web.ID, home.ID}, next.Order)
		assert.Equal(t, webHead, next.PRs[web.ID].Head)
		stale := &api.AgentMergeAllOption{Order: next.Order, PRs: maps.Clone(next.PRs)}
		stale.PRs[web.ID] = api.AgentMergePick{PRID: next.PRs[web.ID].PRID, Head: task.BranchSHA}
		refused = click(token, stale, http.StatusConflict)
		assert.Equal(t, "moved", refused.Error)
		assert.Len(t, refused.Current["prs"], 3)

		// web's checks haven't passed: the run stops before merging anything
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/web/branch_protections", &api.CreateBranchProtectionOption{
			RuleName: web.DefaultBranch, EnableStatusCheck: true, StatusCheckContexts: []string{"ci"},
		}).AddTokenAuth(ownerToken), http.StatusCreated)
		click(token, next, http.StatusOK)
		stopped := settled()
		assert.Equal(t, []any{agent.MergeStopped, web.ID, agent.MergeStopChecks}, []any{stopped.MergeState, stopped.MergeStoppedAt, stopped.MergeReason})
		assert.False(t, pullOf(billing).HasMerged, "nothing merges while any pull request fails its checks")
		g := gitOf(token)
		assert.Equal(t, []any{"user2/web", agent.MergeStopChecks}, []any{g.StoppedAt, g.Reason})
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/web/statuses/"+webHead, map[string]any{"state": "success", "context": "ci"}).AddTokenAuth(token), http.StatusCreated)

		var hook func(repoID int64, merged bool) error
		anorak_service.MergeAllHook = func(_ context.Context, repoID int64, merged bool) error {
			if hook == nil {
				return nil
			}
			return hook(repoID, merged)
		}
		defer func() { anorak_service.MergeAllHook = nil }()

		// billing's pull request moves to another base between its check and its merge: the run stops there
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/billing/branches", api.CreateBranchRepoOption{BranchName: "other", OldBranchName: billing.DefaultBranch}).AddTokenAuth(token), http.StatusCreated)
		billingPR := row(billing).PRIndex
		retarget := func(base string) {
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos/user2/billing/pulls/%d", billingPR), api.EditPullRequestOption{Base: base}).AddTokenAuth(token), http.StatusCreated)
		}
		hook = func(repoID int64, merged bool) error {
			if repoID == billing.ID && !merged {
				retarget("other")
			}
			return nil
		}
		click(token, gitOf(token).Next, http.StatusOK)
		stopped = settled()
		assert.Equal(t, []any{agent.MergeStopped, billing.ID, agent.MergeStopPRChanged}, []any{stopped.MergeState, stopped.MergeStoppedAt, stopped.MergeReason})
		assert.False(t, pullOf(billing).HasMerged, "not merged into the base it moved to")
		hook = nil
		retarget(billing.DefaultBranch)
		require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))

		// the server stops after billing's merge, before its event: the run picks up from there, and a change to
		// home's pull request after web's merge stops it at home
		crashed := make(chan struct{})
		hook = func(repoID int64, merged bool) error {
			switch {
			case repoID == billing.ID && !merged:
				setting.AnorakAgents.AddedRepos = false // the merge's own event isn't written either
			case repoID == billing.ID:
				setting.AnorakAgents.AddedRepos = true
				close(crashed)
				return errors.New("server stopped")
			case repoID == web.ID && merged:
				refused := click(token, &api.AgentMergeAllOption{}, http.StatusConflict)
				assert.Equal(t, "merge_running", refused.Error)
				commit("repo1", task.Branch, "late.txt")
			}
			return nil
		}
		click(token, gitOf(token).Next, http.StatusOK)
		<-crashed
		require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))
		assert.Equal(t, agent.MergeRunning, taskNow().MergeState)
		assert.True(t, pullOf(billing).HasMerged)
		assert.Empty(t, mergedEvents()[billing.ID])
		run := taskNow().MergeRun
		require.NoError(t, anorak_service.ReconcileAgents(ctx))
		stopped = settled()
		assert.Equal(t, []any{agent.MergeStopped, home.ID, agent.MergeStopPRChanged}, []any{stopped.MergeState, stopped.MergeStoppedAt, stopped.MergeReason})
		events := mergedEvents()
		require.Len(t, events[billing.ID], 1, "recorded once, after the restart")
		require.Len(t, events[web.ID], 1)
		assert.Equal(t, []any{run, run}, []any{events[billing.ID][0].Run, events[web.ID][0].Run})
		assert.NotEmpty(t, row(billing).MergedSHA)
		assert.False(t, pullOf(home).HasMerged)
		assert.Empty(t, events[home.ID])
		g = gitOf(token)
		assert.ElementsMatch(t, []string{"user2/billing", "user2/web"}, g.Merged)
		require.NotNil(t, g.Next)
		assert.Equal(t, []int64{home.ID}, g.Next.Order, "the rest is home's alone")

		// merge the rest, from the task page; the server stops after home's merge, before its event
		crashed = make(chan struct{})
		hook = func(_ int64, merged bool) error {
			if !merged {
				return nil
			}
			hook = nil
			close(crashed)
			return errors.New("server stopped")
		}
		webPost(driverWeb, "/merge-all", g.Next, http.StatusOK)
		<-crashed
		require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))
		run = taskNow().MergeRun
		require.NoError(t, anorak_service.ReconcileAgents(ctx))
		finished := settled()
		assert.Equal(t, agent.MergeFinished, finished.MergeState)
		assert.True(t, pullOf(home).HasMerged)
		homeMerged := pullOf(home)
		assert.Equal(t, []agent.RepoPRMerged{{RepoID: home.ID, Index: homeMerged.Index, SHA: homeMerged.MergedCommitID, Run: run}}, mergedEvents()[home.ID], "recorded once, after the restart")
		assert.Nil(t, gitOf(token).Next)

		// the chat names every repo to every reader, and links and numbers only the pull requests they read
		var page struct {
			Events []struct {
				Kind string         `json:"kind"`
				Data map[string]any `json:"data"`
			} `json:"events"`
			Repos map[int64]struct {
				Name  string `json:"name"`
				URL   string `json:"url"`
				Pulls bool   `json:"pulls"`
			} `json:"repos"`
		}
		DecodeJSON(t, otherWeb.MakeRequest(t, NewRequest(t, "GET", pagePath+"/events"), http.StatusOK), &page)
		assert.Equal(t, "user2/billing", page.Repos[billing.ID].Name)
		assert.Empty(t, page.Repos[billing.ID].URL)
		assert.True(t, page.Repos[home.ID].Pulls)
		indexes := map[float64]bool{}
		for _, e := range page.Events {
			if e.Kind == string(agent.KindRepoPRMerged) || e.Kind == string(agent.KindRepoPROpened) {
				_, has := e.Data["index"]
				id, _ := e.Data["repo_id"].(float64)
				indexes[id] = has
			}
		}
		assert.Equal(t, map[float64]bool{float64(billing.ID): false, float64(web.ID): false, float64(home.ID): true}, indexes)
		DecodeJSON(t, driverWeb.MakeRequest(t, NewRequest(t, "GET", pagePath+"/events"), http.StatusOK), &page)
		assert.NotEmpty(t, page.Repos[billing.ID].URL)
	})
}
