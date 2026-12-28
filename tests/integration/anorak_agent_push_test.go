// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	repo_router "gitea.dev/routers/web/repo"
	anorak_service "gitea.dev/services/anorak"
	notify_service "gitea.dev/services/notify"
	repo_service "gitea.dev/services/repository"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentPushToken pushes over smart HTTP with an attempt's push token: it fast-forwards the task branch and
// does nothing else, and only while its attempt holds the lease. On the API it has the driver's access, while the lease lasts.
func TestAnorakAgentPushToken(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		// private, so git sends the token for fetches too instead of reading anonymously
		_, err := db.GetEngine(ctx).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
		require.NoError(t, err)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
		// the driver is a collaborator, so their permission can be taken away
		driver := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, driver, perm_model.AccessModeWrite))
		conn := connectAnorakEngine(t, 1, driver.ID)
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
		require.NoError(t, err)
		run := func(index int64, cmd anorak_service.AgentCommand) *anorak_service.AgentCommandResult {
			cmd.IdempotencyKey = uuid.NewString()
			r, err := anorak_service.RunAgentCommand(ctx, driver, perm, repo, index, cmd)
			require.NoError(t, err)
			return r
		}
		lease := func(index int64) string {
			attempt, _, _, err := anorak_service.GrantLease(ctx, repo, index, conn.RunnerID, conn.ID)
			require.NoError(t, err)
			return attempt
		}
		remote := func(token, path string) *url.URL {
			r := *u
			r.Path, r.User = path, url.UserPassword("agent", token)
			return &r
		}

		// a planning attempt fetches and pushes nothing
		index := run(0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Text: "plan it"}).Index
		planAttempt := lease(index)
		clone := t.TempDir()
		doGitClone(clone, remote(anorak_model.AgentPushToken(planAttempt), "/user2/repo1.git"))(t)
		doGitPushTestRepositoryFail(clone, "origin", "HEAD:master")(t)
		storeReq := NewRequest(t, "GET", "/user2/repo1.agents.git/info/refs?service=git-upload-pack").AddBasicAuth("agent", anorak_model.AgentPushToken(planAttempt))
		assert.Equal(t, http.StatusForbidden, MakeRequest(t, storeReq, NoExpectedStatus).Code, "nor the agents store")
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1").AddTokenAuth(anorak_model.AgentPushToken(planAttempt)), http.StatusOK)
		MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/issues", &api.CreateIssueOption{Title: "x"}).
			AddTokenAuth(anorak_model.AgentPushToken(planAttempt)), http.StatusCreated) // planning attempts have the whole API too
		approve := fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d/plan/approve", index)
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", approve, map[string]string{"revision_id": "r"}).
			AddTokenAuth(anorak_model.AgentPushToken(planAttempt)), http.StatusForbidden)
		assert.Contains(t, resp.Body.String(), "only reads agents", "but never approves its own plan")
		send := fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d/upstream", index)
		resp = MakeRequest(t, NewRequestWithJSON(t, "POST", send, map[string]string{"head_sha": "x"}).
			AddTokenAuth(anorak_model.AgentPushToken(planAttempt)), http.StatusForbidden)
		assert.Contains(t, resp.Body.String(), "only reads agents", "nor sends its work upstream")
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(anorak_model.AgentReadToken(planAttempt)), http.StatusUnauthorized)
		for _, path := range []string{"/api/v1/user/agents/memory", "/api/v1/repos/user2/repo1/agents/memory", "/api/v1/repos/user2/repo1/agents/memories"} {
			resp = MakeRequest(t, NewRequest(t, "GET", path).AddTokenAuth(anorak_model.AgentPushToken(planAttempt)), http.StatusForbidden)
			assert.Contains(t, resp.Body.String(), "only with its memory tool", "memory isn't read over the API either")
		}
		resp = MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/repos/user2/repo1/agents/workspace", map[string]string{"workspace_mode": "project"}).
			AddTokenAuth(anorak_model.AgentPushToken(planAttempt)), http.StatusForbidden)
		assert.Contains(t, resp.Body.String(), "only reads agents", "nor the repo's agent settings")
		resp = MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/user/agents/permissions", map[string]string{"delete": "do"}).
			AddTokenAuth(anorak_model.AgentPushToken(planAttempt)), http.StatusForbidden)
		assert.Contains(t, resp.Body.String(), "only reads agents", "nor what agents may do")
		resp = MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/git-hosts", map[string]string{"host": "github", "token": "ghp_x"}).
			AddTokenAuth(anorak_model.AgentPushToken(planAttempt)), http.StatusForbidden)
		assert.Contains(t, resp.Body.String(), "Git host sign-ins", "nor their driver's Git host sign-ins")

		task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
		require.NoError(t, err)
		revision := uuid.Must(uuid.NewV7()).String()
		event := func(kind agent.Kind, data any) anorak_service.RunnerEvent {
			b, _ := json.Marshal(data)
			return anorak_service.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: kind, Turn: task.TurnID, Data: b}
		}
		_, err = anorak_service.IngestRunnerBatch(ctx, repo, index, conn.RunnerID, planAttempt, task.Generation, []anorak_service.RunnerEvent{
			event(agent.KindPlanRevised, agent.PlanRevised{RevisionID: revision, Number: 1, Text: "plan"}),
			event(agent.KindTurnCompleted, agent.TurnCompleted{PlanRevision: revision}),
		})
		require.NoError(t, err)
		run(index, anorak_service.AgentCommand{Op: anorak_service.OpApprovePlan, RevisionID: revision})
		task, _, err = anorak_model.GetAgentTask(ctx, repo.ID, index)
		require.NoError(t, err)
		branch := task.Branch

		gitRepo, err := git.OpenRepository(ctx, repo)
		require.NoError(t, err)
		defer gitRepo.Close()
		head := func(name string) string {
			id, err := gitRepo.GetBranchCommitID(ctx, name)
			require.NoError(t, err)
			return id
		}
		commit := func(content string) {
			doGitCheckoutWriteFileCommit(localGitAddCommitOptions{LocalRepoPath: clone, CheckoutBranch: branch, TreeFilePath: "agent.txt", TreeFileContent: content})(t)
		}
		setRemote := func(token string) {
			_, _, err := gitcmd.NewCommand("remote", "set-url", "origin").AddDynamicArguments(remote(token, "/user2/repo1.git").String()).WithDir(clone).RunStdString(ctx)
			require.NoError(t, err)
		}

		// a build attempt fast-forwards the task branch
		buildAttempt, buildGen, _, err := anorak_service.GrantLease(ctx, repo, index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		token := anorak_model.AgentPushToken(buildAttempt)
		setRemote(token)
		_, _, err = gitcmd.NewCommand("fetch", "origin").WithDir(clone).RunStdString(ctx)
		require.NoError(t, err)
		commit("one")
		doGitPushTestRepository(clone, "origin", branch)(t)
		landed := head(branch)

		t.Run("Refused", func(t *testing.T) {
			commit("two")
			for name, args := range map[string][]string{
				"force":        {"--force", "HEAD~2:refs/heads/" + branch},
				"create":       {"HEAD:refs/heads/agent-new"},
				"other branch": {"--force", "HEAD:refs/heads/branch2"},
				"tag":          {"HEAD:refs/tags/agent-tag"},
				"custom ref":   {"HEAD:refs/agent/x"},
				"delete":       {":refs/heads/" + branch},
				"mixed":        {branch, "HEAD:refs/heads/agent-new"},
			} {
				doGitPushTestRepositoryFail(clone, append([]string{"origin"}, args...)...)(t)
				assert.Equal(t, landed, head(branch), name)
			}
			repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo2, driver, perm_model.AccessModeWrite)) // the driver can, the token can't
			doGitCloneFail(remote(token, "/user2/repo2.git"))(t)
			doGitCloneFail(remote(token, "/user2/repo1.wiki.git"))(t)
			MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/repo1.git/info/lfs/objects/batch", map[string]any{"operation": "upload"}).
				AddBasicAuth("agent", token).SetHeader("Accept", "application/vnd.git-lfs+json"), http.StatusUnauthorized)
		})

		t.Run("API", func(t *testing.T) { // tea uses the push token with the driver's whole API access
			me := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").SetHeader("Authorization", "token "+token), http.StatusOK), &api.User{})
			assert.Equal(t, driver.Name, me.UserName)
			MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo2").AddBasicAuth("agent", token), http.StatusOK)
			pr := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/pulls", &api.CreatePullRequestOption{
				Head: branch, Base: "master", Title: "Add dark mode",
			}).AddTokenAuth(token), http.StatusCreated), &api.PullRequest{})
			assert.Equal(t, driver.Name, pr.Poster.UserName)
		})

		t.Run("Protected", func(t *testing.T) {
			rule := &git_model.ProtectedBranch{RepoID: repo.ID, RuleName: branch}
			require.NoError(t, git_model.UpdateProtectBranch(ctx, repo, rule, git_model.WhitelistOptions{}))
			doGitPushTestRepositoryFail(clone, "origin", branch)(t)
			assert.Equal(t, landed, head(branch), "the driver's branch protection still applies")
			require.NoError(t, git_model.DeleteProtectedBranch(ctx, repo, rule.ID))
		})

		t.Run("LinkedCIRepo", func(t *testing.T) {
			owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
			ci, err := repo_service.CreateRepository(ctx, owner, owner, repo_service.CreateRepoOptions{Name: "repo1-ci", AutoInit: true, Readme: "Default", IsPrivate: true}) // with hooks, which fixtures lack
			require.NoError(t, err)
			require.NoError(t, anorak_service.SetPipelineRepo(ctx, ci, true))
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ci, driver, perm_model.AccessModeWrite)) // so the driver merges too
			_, err = anorak_model.AddCILink(ctx, repo.ID, ci.ID, 2)
			require.NoError(t, err)
			runner, _, err := db.GetByID[anorak_model.AgentRunner](ctx, conn.RunnerID)
			require.NoError(t, err)
			// the proposals and merges below stand for approved ones (services/anorak TestCheckLeaseTool checks the cards)
			_, err = db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Where("repo_id = ?", repo.ID).Update(map[string]any{"permissions": `{"pipelines":"do"}`})
			require.NoError(t, err)
			home := loginUser(t, driver.Name).MakeRequest(t, NewRequest(t, "GET", "/?repo=user2/repo1&ci_repo=user2/repo1-ci"), http.StatusOK).Body.String()
			assert.Contains(t, home, "Write a pipeline for this repository in the pipeline repository user2/repo1-ci", "Ask an agent fills the prompt in")
			home = loginUser(t, driver.Name).MakeRequest(t, NewRequest(t, "GET", "/?repo=user2/repo1&ci_repo=user2/repo2"), http.StatusOK).Body.String()
			assert.NotContains(t, home, "Write a pipeline for this repository", "only for a linked pipeline repo")
			home = loginUser(t, driver.Name).MakeRequest(t, NewRequest(t, "GET", "/?repo=user2/repo1&pipeline=1"), http.StatusOK).Body.String()
			assert.Contains(t, home, "Write this repository&#39;s first pipeline", "the first-pipeline page's Ask an agent")
			ciGit, err := git.OpenRepository(ctx, ci)
			require.NoError(t, err)
			defer ciGit.Close()
			ciBranch := "repo1/" + branch
			ciClone := t.TempDir()
			doGitClone(ciClone, remote(token, "/user2/repo1-ci.git"))(t) // a linked CI repo fetches
			require.NoError(t, os.MkdirAll(filepath.Join(ciClone, "pipelines"), 0o755))
			const job = "jobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
			ciCommit := func(on string) {
				doGitCheckoutWriteFileCommit(localGitAddCommitOptions{LocalRepoPath: ciClone, CheckoutBranch: ciBranch, TreeFilePath: "pipelines/build.yml", TreeFileContent: on + job})(t)
			}
			fetchCI := func() {
				_, _, err := gitcmd.NewCommand("fetch", "origin").WithDir(ciClone).RunStdString(ctx)
				require.NoError(t, err)
			}
			_, _, err = gitcmd.NewCommand("checkout", "-b").AddDynamicArguments(ciBranch).WithDir(ciClone).RunStdString(ctx)
			require.NoError(t, err)
			doGitPushTestRepositoryFail(ciClone, "origin", "HEAD:refs/heads/"+ciBranch)(t) // a push never makes the branch

			b, err := anorak_service.AgentLeaseStartCIBranch(ctx, runner, buildAttempt, buildGen, "")
			require.NoError(t, err)
			assert.Equal(t, ciBranch, b.Branch)
			again, err := anorak_service.AgentLeaseStartCIBranch(ctx, runner, buildAttempt, buildGen, ci.FullName())
			require.NoError(t, err)
			assert.Equal(t, b.BaseSHA, again.BaseSHA, "a second call answers the same branch")
			ciHead := func() string {
				id, err := ciGit.GetBranchCommitID(ctx, ciBranch)
				require.NoError(t, err)
				return id
			}
			assert.Equal(t, b.BaseSHA, ciHead())

			fetchCI()
			_, _, err = gitcmd.NewCommand("reset", "--hard").AddDynamicArguments("origin/" + ciBranch).WithDir(ciClone).RunStdString(ctx)
			require.NoError(t, err)
			ciCommit("on: push\n")
			doGitPushTestRepository(ciClone, "origin", ciBranch)(t)
			pushed := ciHead()
			for name, args := range map[string][]string{
				"default branch": {"--force", "HEAD:refs/heads/master"},
				"create":         {"HEAD:refs/heads/agent-new"},
				"tag":            {"HEAD:refs/tags/agent-tag"},
				"delete":         {":refs/heads/" + ciBranch},
				"force":          {"--force", "HEAD~1:refs/heads/" + ciBranch},
			} {
				doGitPushTestRepositoryFail(ciClone, append([]string{"origin"}, args...)...)(t)
				assert.Equal(t, pushed, ciHead(), name)
			}
			doGitCheckoutWriteFileCommit(localGitAddCommitOptions{LocalRepoPath: ciClone, CheckoutBranch: ciBranch, TreeFilePath: "pipelines/nightly build.yml", TreeFileContent: "on:\n  schedule:\n    - cron: '0 2 * * *'\nanorak:\n  status: nightly\n" + job})(t)
			setDefault := func(name string) {
				_, err := db.GetEngine(ctx).ID(ci.ID).Cols("default_branch").Update(&repo_model.Repository{DefaultBranch: name})
				require.NoError(t, err)
			}
			setDefault(ciBranch)
			doGitPushTestRepositoryFail(ciClone, "origin", ciBranch)(t)
			assert.Equal(t, pushed, ciHead(), "made the default branch since, it takes no push")
			setDefault(ci.DefaultBranch)
			doGitPushTestRepository(ciClone, "origin", ciBranch)(t)

			check, _, err := anorak_service.AgentLeaseProposeCIChange(ctx, runner, buildAttempt, buildGen, "", "Add a build pipeline", "", true)
			require.NoError(t, err)
			assert.Equal(t, 2, check.Commits)
			assert.Equal(t, []string{"pipelines/build.yml", "pipelines/nightly build.yml"}, check.Files, "names as they are")
			_, _, err = anorak_service.AgentLeaseProposeCIChange(ctx, runner, buildAttempt, buildGen, "", "Add a build pipeline", strings.Repeat("0", 40), false)
			assert.ErrorContains(t, err, "moved since the card showed it")
			_, draft, err := anorak_service.AgentLeaseProposeCIChange(ctx, runner, buildAttempt, buildGen, "", "Add a build pipeline", check.At, false)
			require.NoError(t, err)
			assert.Equal(t, []any{ciBranch, ciHead(), "ready"}, []any{draft.Branch, draft.Head, draft.State})
			assert.Contains(t, draft.URL, "/user2/repo1-ci/pipelines?ref=")
			unittest.AssertNotExistsBean(t, &issues_model.PullRequest{BaseRepoID: ci.ID}) // ready to promote opens nothing
			journal := func(kind agent.Kind) []agent.Envelope {
				events, _, err := anorak_service.ListAgentEvents(ctx, repo, index, 0, 0)
				require.NoError(t, err)
				var out []agent.Envelope
				for _, e := range events {
					if e.Kind == kind {
						out = append(out, e)
					}
				}
				return out
			}
			cards := journal(agent.KindPipelineDraft)
			require.Len(t, cards, 1, "the chat's draft card")
			assert.JSONEq(t, fmt.Sprintf(`{"repo":"user2/repo1-ci","branch":%q,"head":%q,"files":["pipelines/build.yml","pipelines/nightly build.yml"],"note":"Add a build pipeline"}`, ciBranch, ciHead()), string(cards[0].Data))

			gitOf := func(session *TestSession) *api.AgentTaskGit {
				return DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%d/git", index)), http.StatusOK), &api.AgentTaskGit{})
			}
			cib := gitOf(loginUser(t, driver.Name)).CIBranches
			require.Len(t, cib, 1, "the side panel's pipeline draft card")
			assert.Equal(t, []any{"user2/repo1-ci", ciBranch, "ok", 2, 0}, []any{cib[0].Repo, cib[0].Branch, cib[0].State, cib[0].Ahead, cib[0].Behind})
			assert.Nil(t, cib[0].Pull)
			reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, reader, perm_model.AccessModeRead))
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ci, reader, perm_model.AccessModeRead))
			assert.NotEmpty(t, gitOf(loginUser(t, reader.Name)).CIBranches, "a reader of both reads the draft")

			card, _, err := anorak_service.AgentLeaseMergeCIChange(ctx, runner, buildAttempt, buildGen, "", agent.CIMergeCard{}, true)
			require.NoError(t, err)
			assert.Equal(t, []any{int64(0), ciHead()}, []any{card.Number, card.Head})
			_, _, err = anorak_service.AgentLeaseMergeCIChange(ctx, runner, buildAttempt, buildGen, "", agent.CIMergeCard{Head: b.BaseSHA}, false)
			assert.ErrorContains(t, err, "got new commits after its card")
			_, merged, err := anorak_service.AgentLeaseMergeCIChange(ctx, runner, buildAttempt, buildGen, "", agent.CIMergeCard{Head: card.Head}, false)
			require.NoError(t, err)
			assert.Equal(t, "merged", merged.State)
			assert.Positive(t, merged.Version)
			assert.Contains(t, merged.Next, "don't call create_pipeline")
			unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: ci.ID, Index: merged.Number, HasMerged: true, MergerID: driver.ID})
			branchHead := func() string {
				id, _ := ciGit.GetBranchCommitID(ctx, ciBranch)
				return id
			}
			assert.Empty(t, branchHead(), "promoted: the draft's branch goes")
			notes := journal(agent.KindCIPullMerged)
			require.Len(t, notes, 1, "the merge reaches the task")
			assert.JSONEq(t, fmt.Sprintf(`{"repo":"user2/repo1-ci","index":%d,"url":%q}`, merged.Number, merged.URL), string(notes[0].Data))
			assert.Equal(t, driver.ID, notes[0].Actor.UserID)
			_, _, err = anorak_service.AgentLeaseMergeCIChange(ctx, runner, buildAttempt, buildGen, "", agent.CIMergeCard{}, true)
			assert.ErrorContains(t, err, "applied already")
			_, repeat, err := anorak_service.AgentLeaseMergeCIChange(ctx, runner, buildAttempt, buildGen, "", agent.CIMergeCard{Head: card.Head}, false)
			require.NoError(t, err)
			assert.Equal(t, merged.Number, repeat.Number, "a repeat changes nothing")

			row, _, err := anorak_model.GetAgentCIBranch(ctx, task.ID, ci.ID)
			require.NoError(t, err)
			ciPull := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: row.PullID})
			notify_service.MergePullRequest(ctx, owner, ciPull)
			gitOf(loginUser(t, driver.Name))
			assert.Len(t, journal(agent.KindCIPullMerged), 1, "once")
			_, err = db.GetEngine(ctx).ID(row.ID).Cols("merge_noted").Update(&anorak_model.AgentCIBranch{MergeNoted: false}) // as if the process stopped after the write
			require.NoError(t, err)
			gitOf(loginUser(t, driver.Name))
			assert.Len(t, journal(agent.KindCIPullMerged), 1, "a write that landed is found in the journal, not made again")
			unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentCIBranch{ID: row.ID, MergeNoted: true})

			production, err := ciGit.GetBranchCommitID(ctx, ci.DefaultBranch)
			require.NoError(t, err)
			restarted, err := anorak_service.AgentLeaseStartCIBranch(ctx, runner, buildAttempt, buildGen, "")
			require.NoError(t, err)
			assert.Equal(t, []any{production, production}, []any{restarted.BaseSHA, branchHead()}, "the next change starts again from production")

			_, err = db.GetEngine(ctx).Where("ci_repo_id = ?", ci.ID).Delete(new(anorak_model.AgentCIBranch))
			require.NoError(t, err)
			_, err = anorak_service.AgentLeaseStartCIBranch(ctx, runner, buildAttempt, buildGen, "")
			assert.ErrorContains(t, err, "someone else's", "a branch there before the row is never taken")
			unittest.AssertNotExistsBean(t, &anorak_model.AgentCIBranch{CIRepoID: ci.ID})
			require.NoError(t, db.Insert(ctx, &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: repo.ID, CIRepoID: ci.ID, Branch: ciBranch, BaseSHA: production, State: anorak_model.CIBranchReady}))
			fetchCI()
			_, _, err = gitcmd.NewCommand("reset", "--hard").AddDynamicArguments("origin/" + ciBranch).WithDir(ciClone).RunStdString(ctx)
			require.NoError(t, err)

			// in the fleet repo runners/ changes only through propose_runner_change; pipelines and the default branch still come in
			require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, ci.ID))
			require.NoError(t, createOrReplaceFileInBranch(owner, ci, "runners/fleet.yaml", ci.DefaultBranch, "runners: []\n"))
			ciCommit("on: [push, pull_request]\n")
			doGitPushTestRepository(ciClone, "origin", ciBranch)(t)
			fetchCI()
			_, _, err = gitcmd.NewCommand("-c", "user.name=a", "-c", "user.email=a@b.c", "merge", "--no-ff", "--no-edit").
				AddDynamicArguments("origin/" + ci.DefaultBranch).WithDir(ciClone).RunStdString(ctx)
			require.NoError(t, err)
			doGitPushTestRepository(ciClone, "origin", ciBranch)(t)
			_, second, err := anorak_service.AgentLeaseProposeCIChange(ctx, runner, buildAttempt, buildGen, "", "Build pull requests too", "", false)
			require.NoError(t, err)
			assert.Equal(t, ciHead(), second.Head)
			pushed = ciHead()
			require.NoError(t, createOrReplaceFileInBranch(owner, ci, "runners/fleet.yaml", ci.DefaultBranch, "runners: [{name: a}]\n"))
			// a copy of the default branch's runners/ without its history: a later change there would make the merge apply it
			doGitCheckoutWriteFileCommit(localGitAddCommitOptions{LocalRepoPath: ciClone, CheckoutBranch: ciBranch, TreeFilePath: "runners/fleet.yaml", TreeFileContent: "runners: [{name: a}]\n"})(t)
			_, stderr, err := gitcmd.NewCommand("push", "origin").AddDynamicArguments(ciBranch).WithDir(ciClone).RunStdString(ctx)
			require.Error(t, err)
			assert.Contains(t, stderr, "change runner templates and the fleet in your task's fleet draft with draft_runner_template")
			assert.Equal(t, pushed, ciHead())
			_, _, err = gitcmd.NewCommand("reset", "--hard", "HEAD~1").WithDir(ciClone).RunStdString(ctx)
			require.NoError(t, err)
			require.NoError(t, anorak_model.SetFleetRepoID(ctx, 0, 0))

			_, err = anorak_model.RemoveCILink(ctx, repo.ID, ci.ID)
			require.NoError(t, err)
			ciCommit("on: pull_request\n")
			doGitPushTestRepositoryFail(ciClone, "origin", ciBranch)(t)
			assert.Equal(t, pushed, ciHead(), "an unlinked pipeline repo takes no push")
			_, err = anorak_service.AgentLeaseStartCIBranch(ctx, runner, buildAttempt, buildGen, "user2/repo2")
			assert.ErrorContains(t, err, "not a pipeline repository this repository links to")
			_, err = anorak_service.AgentLeaseStartCIBranch(ctx, runner, buildAttempt, buildGen, "")
			assert.ErrorContains(t, err, "links no pipeline repository: ask the person to make one", "no repo and nothing linked: nothing is made")
			linked, err := anorak_model.ListCILinks(ctx, repo.ID)
			require.NoError(t, err)
			assert.Empty(t, linked)

			repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}) // the driver changes its code (Refused)
			require.NoError(t, anorak_model.MarkPipelineRepo(ctx, repo2))
			defer func() { require.NoError(t, anorak_model.UnmarkPipelineRepo(ctx, repo2.ID)) }()
			for _, r := range []*repo_model.Repository{ci, repo2} {
				_, err = anorak_model.AddCILink(ctx, repo.ID, r.ID, 2)
				require.NoError(t, err)
			}
			_, err = anorak_service.AgentLeaseStartCIBranch(ctx, runner, buildAttempt, buildGen, "")
			assert.ErrorContains(t, err, "links several pipeline repositories user4 can change (user2/repo1-ci, user2/repo2): name one with repo")
			_, err = anorak_model.RemoveCILink(ctx, repo.ID, repo2.ID)
			require.NoError(t, err)
			b, err = anorak_service.AgentLeaseStartCIBranch(ctx, runner, buildAttempt, buildGen, "")
			require.NoError(t, err, "the one linked pipeline repository")
			assert.Equal(t, ci.FullName(), b.Repo)
		})

		t.Run("Revoked", func(t *testing.T) {
			fetch := func() error {
				_, _, err := gitcmd.NewCommand("fetch", "origin").WithDir(clone).RunStdString(ctx)
				return err
			}
			refused := func(name string) {
				assert.Error(t, fetch(), name)
				MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddTokenAuth(token), http.StatusConflict) // the lease check's own status
				doGitPushTestRepositoryFail(clone, "origin", branch)(t)
				assert.Equal(t, landed, head(branch), name)
			}
			setLease := func(expiresAt int64) {
				_, err := db.GetEngine(ctx).Table(new(anorak_model.AgentLease)).Where("task_id = ?", task.ID).Update(map[string]any{"expires_at": expiresAt})
				require.NoError(t, err)
			}
			setLease(time.Now().Add(-time.Second).UnixMilli())
			refused("an expired lease")
			setLease(time.Now().Add(agent.LeaseTTL).UnixMilli())

			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, driver, perm_model.AccessModeRead))
			refused("the driver lost Code write")
			require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, driver, perm_model.AccessModeWrite))

			_, err := db.DeleteByBean(ctx, &repo_model.RepoUnit{RepoID: repo.ID, Type: unit_model.TypeAgents})
			require.NoError(t, err)
			refused("the repo turned Agents off")
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: repo.ID, Type: unit_model.TypeAgents}))
			require.NoError(t, fetch(), "with all of it back, the token works again")
		})

		t.Run("FencedAfterCheck", func(t *testing.T) {
			stopped := false
			defer test.MockVariableValue(&repo_router.AgentGitChecked, func(r *http.Request) {
				if r.Method == http.MethodPost && !stopped {
					stopped = true
					run(index, anorak_service.AgentCommand{Op: anorak_service.OpStop})
				}
			})()
			doGitPushTestRepositoryFail(clone, "origin", branch)(t)
			require.True(t, stopped)
			assert.Equal(t, landed, head(branch), "the hook checks the lease again")
		})

		t.Run("OldGeneration", func(t *testing.T) {
			task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
			require.NoError(t, err)
			run(index, anorak_service.AgentCommand{Op: anorak_service.OpResume, AfterSeq: task.HeadSeq})
			next := anorak_model.AgentPushToken(lease(index))
			doGitPushTestRepositoryFail(clone, "origin", branch)(t)
			setRemote(next)
			doGitPushTestRepository(clone, "origin", branch)(t)
			assert.NotEqual(t, landed, head(branch))
		})

		t.Run("Human", func(t *testing.T) {
			human := *u
			human.Path, human.User = "/user2/repo1.git", url.UserPassword("user2", userPassword)
			_, _, err := gitcmd.NewCommand("remote", "set-url", "origin").AddDynamicArguments(human.String()).WithDir(clone).RunStdString(ctx)
			require.NoError(t, err)
			doGitPushTestRepository(clone, "origin", "--force", "HEAD~1:refs/heads/"+branch)(t)
		})
	})
}
