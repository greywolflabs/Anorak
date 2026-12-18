// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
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
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/forms"
	repo_service "gitea.dev/services/repository"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentAddedReposPulls: Open pull request opens one in the task's repo and in each added repo with work,
// tells per repo why one got none and opens it on the next call, records one opened by hand instead of opening
// another, keeps the more-open repo's generic, follows merges, and each pull request's page lists the others only to
// those who may see them.
func TestAnorakAgentAddedReposPulls(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		_, err := db.GetEngine(ctx).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
		require.NoError(t, err)
		home := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
		owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		driver := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5}) // reads web, later billing, never home
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, home, driver, perm_model.AccessModeWrite))
		added := map[string]*repo_model.Repository{}
		for _, name := range []string{"billing", "web"} {
			r, err := repo_service.CreateRepository(ctx, owner, owner, repo_service.CreateRepoOptions{Name: name, AutoInit: true, Readme: "Default", IsPrivate: true})
			require.NoError(t, err)
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: r.ID, Type: unit_model.TypeAgents}))
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, r, driver, perm_model.AccessModeWrite))
			added[name] = r
		}
		billing, web := added["billing"], added["web"]
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, web, reader, perm_model.AccessModeRead)) // web is more open than home
		conn := connectAnorakEngine(t, home.ID, driver.ID)
		runner, _, err := db.GetByID[anorak_model.AgentRunner](ctx, conn.RunnerID)
		require.NoError(t, err)
		runner.Capabilities.Extensions = append(runner.Capabilities.Extensions, agent.ExtensionAddedRepos)
		_, err = db.GetEngine(ctx).ID(runner.ID).Cols("capabilities").Update(runner)
		require.NoError(t, err)
		token := getUserToken(t, driver.Name, auth_model.AccessTokenScopeWriteRepository)

		created := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/agents/tasks", &api.CreateAgentTaskOption{
			Title: "Add refunds", BaseBranch: "master", Engine: "claude", Text: "build it", Mode: "build",
			Repos: []api.AgentTaskRepoOption{{Repo: "user2/billing"}, {Repo: "user2/web", Name: "refunds"}},
		}).AddTokenAuth(token).SetHeader("Idempotency-Key", uuid.NewString()), http.StatusCreated), &api.AgentCommandResult{})
		index := created.Index
		task, _, err := anorak_model.GetAgentTask(ctx, home.ID, index)
		require.NoError(t, err)
		row := func(r *repo_model.Repository) *anorak_model.AgentTaskRepo {
			got, has, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, r.ID)
			require.NoError(t, err)
			require.True(t, has)
			return got
		}
		billingBranch, webBranch := row(billing).Branch, row(web).Branch
		assert.Equal(t, fmt.Sprintf("task/%d-refunds", index), webBranch, "web's name says nothing of home")

		attempt, gen, _, err := anorak_service.GrantLease(ctx, home, index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		checkpoint := func(sha string) {
			t.Helper()
			fresh, _, err := anorak_model.GetAgentTask(ctx, home.ID, index)
			require.NoError(t, err)
			b, err := json.Marshal(agent.Checkpoint{SHA: sha, Branch: task.Branch})
			require.NoError(t, err)
			_, err = anorak_service.IngestRunnerBatch(ctx, home, index, conn.RunnerID, attempt, gen, []anorak_service.RunnerEvent{{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindCheckpoint, Turn: fresh.TurnID, Data: b}})
			require.NoError(t, err)
		}
		checkpoint(task.BranchSHA)

		pullPath := fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d/pull", index)
		open := func(key string) *api.AgentCommandResult {
			t.Helper()
			return DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", pullPath, api.AgentOpenPROption{}).AddTokenAuth(token).SetHeader("Idempotency-Key", key), http.StatusOK), &api.AgentCommandResult{})
		}
		reposOf := func(raw any) map[string]string {
			out := map[string]string{}
			list, _ := raw.([]any)
			for _, item := range list {
				m, _ := item.(map[string]any)
				repo, _ := m["repo"].(string)
				reason, _ := m["reason"].(string)
				out[repo] = reason
			}
			return out
		}

		// nothing ahead anywhere: refused as home is, with every repo's reason
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", pullPath, api.AgentOpenPROption{}).AddTokenAuth(token).SetHeader("Idempotency-Key", uuid.NewString()), http.StatusConflict)
		refused := DecodeJSON(t, resp, &api.AgentError{})
		assert.Equal(t, "nothing_ahead", refused.Error)
		assert.Equal(t, map[string]string{"user2/billing": "nothing_ahead", "user2/web": "nothing_ahead"}, reposOf(refused.Current["repos"]))

		commit := func(owner, repo, branch, file string) string {
			t.Helper()
			f := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/%s/contents/%s", owner, repo, file), api.CreateFileOptions{
				FileOptions: api.FileOptions{BranchName: branch, Message: "add " + file}, ContentBase64: "cmVmdW5kcw==",
			}).AddTokenAuth(token), http.StatusCreated), &api.FileResponse{})
			return f.Commit.SHA
		}
		checkpoint(commit("user2", "repo1", task.Branch, "refunds.txt"))
		commit("user2", "billing", billingBranch, "refunds.txt")
		commit("user2", "web", webBranch, "refunds.txt")
		require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))

		// billing's pull request opened by hand is the task's, and isn't opened twice
		byHand := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/billing/pulls", api.CreatePullRequestOption{
			Head: billingBranch, Base: billing.DefaultBranch, Title: "Refunds in billing",
		}).AddTokenAuth(token), http.StatusCreated), &api.PullRequest{})
		assert.Equal(t, byHand.Index, row(billing).PRIndex, "recorded as it opened")

		// web takes no pull requests now: the others open, and web says why
		_, err = db.GetEngine(ctx).Where("repo_id = ? AND type = ?", web.ID, unit_model.TypePullRequests).Delete(new(repo_model.RepoUnit))
		require.NoError(t, err)
		key := uuid.NewString()
		first := open(key)
		require.NotZero(t, first.PRIndex)
		assert.Equal(t, []*api.AgentCommandRepoPull{{Repo: "user2/billing", PRIndex: byHand.Index}, {Repo: "user2/web", Reason: "no_pulls"}}, first.Repos)
		replayed := open(key)
		assert.Equal(t, []any{first.PRIndex, true}, []any{replayed.PRIndex, replayed.Replayed})
		assert.Equal(t, []*api.AgentCommandRepoPull{{Repo: "user2/billing", PRIndex: byHand.Index}, {Repo: "user2/web"}}, replayed.Repos, "a replay answers what stands")

		gitOf := func(tok string) *api.AgentTaskGit {
			t.Helper()
			return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d/git", index)).AddTokenAuth(tok), http.StatusOK), &api.AgentTaskGit{})
		}
		g := gitOf(token)
		require.Len(t, g.Repos, 2)
		assert.Equal(t, []any{"user2/web", "no_pulls", (*api.AgentGitPull)(nil)}, []any{g.Repos[1].Repo, g.Repos[1].Blocker, g.Repos[1].Pull}, "nothing of a pull request without Pull requests read")
		assert.Equal(t, []any{"user2/billing", "pull_exists", byHand.Index}, []any{g.Repos[0].Repo, g.Repos[0].Blocker, g.Repos[0].Pull.Index})

		// back on, the next call opens web's alone
		require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: web.ID, Type: unit_model.TypePullRequests, Config: &repo_model.PullRequestsConfig{AllowMerge: true}}))
		secondKey := uuid.NewString()
		second := open(secondKey)
		assert.Equal(t, first.PRIndex, second.PRIndex)
		webPR := row(web).PRIndex
		require.NotZero(t, webPR)

		// a replay answers what the caller can read now
		_, err = db.GetEngine(ctx).Where("repo_id = ? AND type = ?", web.ID, unit_model.TypePullRequests).Delete(new(repo_model.RepoUnit))
		require.NoError(t, err)
		assert.Equal(t, []*api.AgentCommandRepoPull{{Repo: "user2/billing", PRIndex: byHand.Index}, {Repo: "user2/web"}}, open(secondKey).Repos)
		require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: web.ID, Type: unit_model.TypePullRequests, Config: &repo_model.PullRequestsConfig{AllowMerge: true}}))
		for r, branch := range map[*repo_model.Repository]string{home: task.Branch, billing: billingBranch, web: webBranch} {
			count, err := db.GetEngine(ctx).Where("base_repo_id = ? AND head_branch = ?", r.ID, branch).Count(new(issues_model.PullRequest))
			require.NoError(t, err)
			assert.Equal(t, int64(1), count, "one pull request in %s", r.Name)
		}
		pull := func(r *repo_model.Repository, n int64) *issues_model.PullRequest {
			pr, err := issues_model.GetPullRequestByIndex(ctx, r.ID, n)
			require.NoError(t, err)
			require.NoError(t, pr.LoadIssue(ctx))
			return pr
		}
		webPull := pull(web, webPR)
		assert.Equal(t, []string{fmt.Sprintf("%d-refunds", index), "Changes from an Anorak task"}, []string{webPull.Issue.Title, webPull.Issue.Content}, "nothing of home in the more-open repo")
		assert.Contains(t, pull(home, first.PRIndex).Issue.Content, "Opened from Anorak task")

		// each page lists the others to those who may see them
		driverWeb, readerWeb := loginUser(t, driver.Name), loginUser(t, reader.Name)
		page := func(s *TestSession, link string) string { // the box alone, empty without one
			body := s.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body.String()
			start := strings.Index(body, `id="agent-pull-set"`)
			if start < 0 {
				return ""
			}
			end := strings.Index(body[start:], "</ol>")
			return body[start : start+max(end, 0)+len("</ol>")]
		}
		box := page(driverWeb, fmt.Sprintf("/user2/billing/pulls/%d", byHand.Index))
		assert.Contains(t, box, "Part of a change across 3 repos")
		assert.Contains(t, box, fmt.Sprintf("task user2/repo1 #%d", index))
		assert.Empty(t, page(readerWeb, fmt.Sprintf("/user2/web/pulls/%d", webPR)), "alone and without the task, the box says nothing")
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, billing, reader, perm_model.AccessModeRead))
		box = page(readerWeb, fmt.Sprintf("/user2/web/pulls/%d", webPR))
		assert.Contains(t, box, "Part of a change across 2 repos")
		assert.NotContains(t, box, "repo1", "nothing of home for a reader who can't read it")

		// merges outside a run are recorded; the close prompt waits for every repo
		merge := func(r *repo_model.Repository, n int64) {
			t.Helper()
			require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))
			MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/%s/pulls/%d/merge", r.Name, n),
				&forms.MergePullRequestForm{Do: string(repo_model.MergeStyleMerge)}).AddTokenAuth(token), http.StatusOK)
		}
		merge(billing, byHand.Index)
		assert.NotEmpty(t, row(billing).MergedSHA)
		require.NotNil(t, gitOf(token).ReposMerged)
		assert.False(t, *gitOf(token).ReposMerged, "web's is open")

		// work after billing's merge gets a new pull request there
		commit("user2", "billing", billingBranch, "more.txt")
		require.NoError(t, queue.GetManager().FlushAll(ctx, 5*time.Second))
		open(uuid.NewString())
		assert.NotEqual(t, byHand.Index, row(billing).PRIndex)
		assert.NotEmpty(t, page(driverWeb, fmt.Sprintf("/user2/billing/pulls/%d", row(billing).PRIndex)))
		assert.Empty(t, page(driverWeb, fmt.Sprintf("/user2/billing/pulls/%d", byHand.Index)), "a replaced pull request is no longer part of it")
		merge(billing, row(billing).PRIndex)
		merge(web, webPR)
		assert.True(t, *gitOf(token).ReposMerged)
	})
}
