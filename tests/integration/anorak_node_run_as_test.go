// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/queue"
	repo_module "gitea.dev/modules/repository"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	notify_service "gitea.dev/services/notify"
	release_service "gitea.dev/services/release"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakNodeRunAs resolves who an agent node runs as: the approver, else the starter, else the person its
// when-no-starter names with a Run as OK for the node's version at the run's CI commit, which their own pushes move
// and anyone else's change to the node clears.
func TestAnorakNodeRunAs(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}) // the OK holder, a collaborator of the CI repo
		user5 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5}) // a fork PR's author
		const file = "pipelines/review.yaml"
		pipelineAt := func(stage, prompt string) string {
			return "on: workflow_call\nenv: {STAGE: " + stage + "}\njobs:\n  review:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n" +
				"        with: {engine: claude, prompt: " + prompt + ", when-no-starter: user4}\n" +
				"  lint:\n    runs-on: anorak\n    steps: [{uses: ./nodes/lint.yaml, with: {when-no-starter: user4}}]\n"
		}
		_, ciRepo, shaA := newAnorakRepos(t, user2, "runas", map[string]string{
			file: pipelineAt("prod", "check it"), "nodes/lint.yaml": "runs:\n  using: anorak/prompt@v1\n  with: {engine: claude, prompt: lint it}\n", "nodes/shared.yaml": "a: 1\n",
		})
		require.NoError(t, repo_service.MakeRepoPrivate(ctx, ciRepo, true))
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ciRepo, user4, perm_model.AccessModeWrite))

		actorIn := func(runFile, commit string, starter, approver int64) (string, error) {
			u, err := anorak_service.NodeActor(ctx, &actions_model.ActionRun{
				TriggerUserID: starter, ApprovedBy: approver, WorkflowID: runFile, WorkflowRepoID: ciRepo.ID, WorkflowCommitSHA: commit,
			}, file, "review")
			if err != nil {
				return "", err
			}
			return u.Name, nil
		}
		actor := func(commit string, starter, approver int64) (string, error) {
			return actorIn(file, commit, starter, approver)
		}
		unattended := func(commit string) string {
			name, err := actor(commit, user_model.ActionsUserID, 0)
			if err != nil {
				var runAs *anorak_service.NodeRunAsError
				require.ErrorAs(t, err, &runAs)
				return runAs.Message
			}
			return name
		}
		pushFile := func(doer *user_model.User, path, content string) string {
			resp, err := files_service.ChangeRepoFiles(ctx, ciRepo, doer, &files_service.ChangeRepoFilesOptions{
				OldBranch: "main", Files: []*files_service.ChangeRepoFile{{Operation: "update", TreePath: path, ContentReader: strings.NewReader(content)}},
			})
			require.NoError(t, err)
			return resp.Commit.SHA
		}
		push := func(doer *user_model.User, content string) string { return pushFile(doer, file, content) }
		okHash := func(node string) string {
			ok, err := anorak_model.GetNodeRunAsOK(ctx, ciRepo.ID, anorak_model.RunAsOnBranch, "main", file, node, user4.ID)
			require.NoError(t, err)
			if ok == nil {
				return ""
			}
			return ok.Hash
		}
		holderHash := func() string { return okHash("review") }
		hashAt := func(commit string) string {
			def, err := anorak_service.ReadNodeDefinition(ctx, ciRepo, commit, file, "review")
			require.NoError(t, err)
			return def.Hash
		}
		page := "/" + ciRepo.FullName() + "/pipelines/" + file + "/review"
		old := loginUser(t, user4.Name).MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines/node?file="+url.QueryEscape(file)+"&node=review"), http.StatusFound)
		assert.Equal(t, page, old.Header().Get("Location"), "the node page's old address redirects")
		okLink := "/" + ciRepo.FullName() + "/pipelines/node/run-as?ref_type=branch&ref=main&file=" + url.QueryEscape(file) + "&node=review"
		giveOK := func(commit string) {
			sess := loginUser(t, user4.Name)
			doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body)
			assert.Equal(t, 1, doc.Find(".pb-runs-as input[name=commit][value='"+commit+"']").Length(), "the page offers user4 the OK for the version it shows")
			sess.MakeRequest(t, NewRequestWithValues(t, "POST", okLink, map[string]string{"commit": commit}), http.StatusSeeOther)
		}

		assert.Equal(t, "user4 hasn't given this node their Run as OK", unattended(shaA))
		loginUser(t, user5.Name).MakeRequest(t, NewRequestWithValues(t, "POST", okLink, map[string]string{"commit": shaA}), http.StatusNotFound)
		giveOK(shaA)
		bot := &user_model.User{Name: "runas-bot", Email: "runas-bot@example.com", Type: user_model.UserTypeBot}
		require.NoError(t, user_model.CreateUser(ctx, bot, &user_model.Meta{}))
		assert.Equal(t, "user4", unattended(shaA), "a run nobody started runs as the holder")
		name, err := actorIn("pipelines/caller.yaml", shaA, user_model.ActionsUserID, 0)
		require.NoError(t, err)
		assert.Equal(t, "user4", name, "the OK covers a caller in the same pipeline repo version too")
		for _, c := range []struct {
			starter, approver int64
			want              string
		}{{user2.ID, 0, "user2"}, {user5.ID, user2.ID, "user2"}, {bot.ID, 0, "user4"}} {
			name, err = actor(shaA, c.starter, c.approver)
			require.NoError(t, err)
			assert.Equal(t, c.want, name, "a starter, or a fork PR's approver, comes before any OK; a bot isn't a starter")
		}

		require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/tags/v1", shaA).WithRepo(ciRepo).Run(ctx))
		shaB := push(user4, pipelineAt("prod", "check it all"))
		require.Eventually(t, func() bool { return holderHash() == hashAt(shaB) }, 10*time.Second, 50*time.Millisecond, "the holder's own push moves the OK")
		assert.Equal(t, "user4", unattended(shaB))
		tagged, err := anorak_service.ResolveCIRef(ctx, ciRepo, anorak_model.CIRefTag, "v1")
		require.NoError(t, err)
		assert.Equal(t, "user4's Run as OK is for another version of this node", unattended(tagged), "a run at the tag's version isn't OKed")
		require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/tags/v1", shaB).WithRepo(ciRepo).Run(ctx))
		tagged, err = anorak_service.ResolveCIRef(ctx, ciRepo, anorak_model.CIRefTag, "v1")
		require.NoError(t, err)
		assert.Equal(t, "user4", unattended(tagged), "the tag moved to the OKed version")

		shaC := push(user2, pipelineAt("dev", "check it all"))
		require.Eventually(t, func() bool { return holderHash() == "" }, 10*time.Second, 50*time.Millisecond, "someone else's change to the workflow env clears the OK")
		assert.Equal(t, "user4 hasn't given this node their Run as OK", unattended(shaC))

		giveOK(shaC)
		sess := loginUser(t, user4.Name)
		doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", strings.TrimSuffix(page, "review")+"lint"), http.StatusOK).Body)
		assert.Equal(t, 1, doc.Find(".pb-runs-as input[name=commit][value='"+shaC+"']").Length(), "a node from a node file takes a Run as OK too")
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", strings.Replace(okLink, "node=review", "node=lint", 1), map[string]string{"commit": shaC}), http.StatusSeeOther)
		lintActor, err := anorak_service.NodeActor(ctx, &actions_model.ActionRun{TriggerUserID: user_model.ActionsUserID, WorkflowID: file, WorkflowRepoID: ciRepo.ID, WorkflowCommitSHA: shaC}, file, "lint")
		require.NoError(t, err)
		assert.Equal(t, "user4", lintActor.Name)
		shaD := pushFile(user2, "nodes/shared.yaml", "a: 2\n")
		require.Eventually(t, func() bool { return okHash("lint") == "" && holderHash() == "" }, 10*time.Second, 50*time.Millisecond,
			"someone else's change to any file of the pipeline repo, such as a node file, clears every OK on the branch")
		require.ErrorIs(t, anorak_service.OKNodeRunAs(ctx, user4, ciRepo, "branch", "main", shaC, file, "lint"), anorak_service.ErrRunAsRefMoved)
		giveOK(shaD)
		assert.Equal(t, "user4", unattended(shaD))

		// the same over the API: list, remove and give again; someone else's only with a push to the branch
		apiRunAs := "/api/v1/repos/" + ciRepo.FullName() + "/pipelines/run-as"
		q := "?ref_type=branch&ref=main&file=" + url.QueryEscape(file) + "&node=review"
		token4 := getUserToken(t, user4.Name, auth_model.AccessTokenScopeWriteRepository)
		listed := *DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", apiRunAs+q).AddTokenAuth(token4), http.StatusOK), &[]api.RunAsOK{})
		require.Len(t, listed, 1)
		assert.Equal(t, []string{"user4", "branch", "main"}, []string{listed[0].User, listed[0].RefType, listed[0].Ref})
		assert.Empty(t, *DecodeJSON(t, MakeRequest(t, NewRequest(t, "DELETE", apiRunAs+"/user4"+q).AddTokenAuth(token4), http.StatusOK), &[]api.RunAsOK{}))
		give := map[string]any{"ref_type": "branch", "ref": "main", "commit": shaC, "file": file, "node": "review"}
		MakeRequest(t, NewRequestWithJSON(t, "POST", apiRunAs, give).AddTokenAuth(token4), http.StatusConflict) // main moved past it
		give["commit"] = shaD
		assert.Len(t, *DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", apiRunAs, give).AddTokenAuth(token4), http.StatusOK), &[]api.RunAsOK{}), 1)
		assert.Equal(t, "user4", unattended(shaD))
		MakeRequest(t, NewRequestWithJSON(t, "POST", apiRunAs, give).AddTokenAuth(getUserToken(t, user5.Name, auth_model.AccessTokenScopeWriteRepository)), http.StatusNotFound)
		token2 := getUserToken(t, user2.Name, auth_model.AccessTokenScopeWriteRepository)
		assert.Empty(t, *DecodeJSON(t, MakeRequest(t, NewRequest(t, "DELETE", apiRunAs+"/user4"+q).AddTokenAuth(token2), http.StatusOK), &[]api.RunAsOK{}), "the branch's pusher removes anyone's")
		MakeRequest(t, NewRequestWithJSON(t, "POST", apiRunAs, give).AddTokenAuth(token4), http.StatusOK)

		require.NoError(t, repo_service.DeleteCollaboration(ctx, ciRepo, user4))
		assert.Equal(t, "user4 can't read "+ciRepo.FullName()+" any more, so their Run as OK is gone", unattended(shaD))
		assert.Empty(t, holderHash())
		require.NoError(t, anorak_model.SaveNodeRunAsOK(ctx, &anorak_model.NodeRunAsOK{OwnerID: user2.ID, CIRepoID: ciRepo.ID, File: file, Node: "review", UserID: user4.ID, RefType: anorak_model.RunAsOnBranch, Ref: "main", Hash: hashAt(shaD)}))
		require.NoError(t, anorak_service.SweepNodeRunAsOKs(ctx))
		assert.Empty(t, holderHash(), "the daily sweep drops it too")
	})
}

// TestAnorakNodeRunAsBranches keeps a Run as OK on the branch it was given on, production: pushes to other branches,
// such as drafts, never move or clear it, a deleted branch takes its OKs along and a renamed one keeps them, and an
// OK given on a tag follows tag pushes only.
func TestAnorakNodeRunAsBranches(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}) // the OK holder
		const file = "pipelines/review.yaml"
		pipelineAt := func(prompt string) string {
			return "on: workflow_call\njobs:\n  review:\n    runs-on: anorak\n    steps:\n      - uses: anorak/agent@v1\n" +
				"        with: {engine: claude, prompt: " + prompt + ", when-no-starter: user4}\n"
		}
		_, ciRepo, shaA := newAnorakRepos(t, user2, "runasbr", map[string]string{file: pipelineAt("a")})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ciRepo, user4, perm_model.AccessModeWrite))

		settle := func() { require.NoError(t, queue.GetManager().FlushAll(ctx, 10*time.Second)) }
		push := func(doer *user_model.User, from, to, prompt string) string {
			resp, err := files_service.ChangeRepoFiles(ctx, ciRepo, doer, &files_service.ChangeRepoFilesOptions{
				OldBranch: from, NewBranch: to, Files: []*files_service.ChangeRepoFile{{Operation: "update", TreePath: file, ContentReader: strings.NewReader(pipelineAt(prompt))}},
			})
			require.NoError(t, err)
			settle()
			return resp.Commit.SHA
		}
		hashAt := func(commit string) string {
			def, err := anorak_service.ReadNodeDefinition(ctx, ciRepo, commit, file, "review")
			require.NoError(t, err)
			return def.Hash
		}
		okOn := func(refType, ref string) *anorak_model.NodeRunAsOK {
			ok, err := anorak_model.GetNodeRunAsOK(ctx, ciRepo.ID, refType, ref, file, "review", user4.ID)
			require.NoError(t, err)
			return ok
		}
		hashOn := func(refType, ref string) string {
			if ok := okOn(refType, ref); ok != nil {
				return ok.Hash
			}
			return ""
		}
		unattended := func(commit string) string {
			u, err := anorak_service.NodeActor(ctx, &actions_model.ActionRun{TriggerUserID: user_model.ActionsUserID, WorkflowID: file, WorkflowRepoID: ciRepo.ID, WorkflowCommitSHA: commit}, file, "review")
			if err != nil {
				return err.Error()
			}
			return u.Name
		}
		give := func(refType, ref, commit string) {
			require.NoError(t, anorak_service.OKNodeRunAs(ctx, user4, ciRepo, refType, ref, commit, file, "review"))
		}

		give("branch", "main", shaA)
		push(user4, "main", "draft/user4", "b")
		assert.Equal(t, hashAt(shaA), hashOn(anorak_model.RunAsOnBranch, "main"), "the holder's draft leaves their production OK")
		assert.Equal(t, "user4", unattended(shaA), "production still runs as them")
		draft2 := push(user2, "main", "draft/user2", "c")
		push(user2, "draft/user4", "draft/user4", "d") // someone else's push to the holder's draft too
		assert.Equal(t, hashAt(shaA), hashOn(anorak_model.RunAsOnBranch, "main"), "someone else's draft clears nobody's OK")
		unittest.AssertCount(t, &anorak_model.NodeRunAsOK{CIRepoID: ciRepo.ID}, 1)

		give("branch", "draft/user2", draft2) // a second branch, a row of its own
		assert.Equal(t, "user4", unattended(draft2))
		shaB := push(user4, "main", "main", "e")
		assert.Equal(t, hashAt(shaB), hashOn(anorak_model.RunAsOnBranch, "main"), "the holder's promote moves their OK")
		assert.Equal(t, hashAt(draft2), hashOn(anorak_model.RunAsOnBranch, "draft/user2"), "and leaves their OK on another branch")
		assert.Equal(t, "user4", unattended(shaB))
		shaC := push(user2, "main", "main", "f")
		assert.Empty(t, hashOn(anorak_model.RunAsOnBranch, "main"), "someone else's promote clears it")
		assert.Equal(t, "user4's Run as OK is for another version of this node", unattended(shaC))
		assert.Equal(t, hashAt(draft2), hashOn(anorak_model.RunAsOnBranch, "draft/user2"))

		_, err := repo_service.RenameBranch(ctx, ciRepo, user2, "draft/user2", "draft/renamed")
		require.NoError(t, err)
		settle()
		assert.Empty(t, hashOn(anorak_model.RunAsOnBranch, "draft/user2"))
		assert.Equal(t, hashAt(draft2), hashOn(anorak_model.RunAsOnBranch, "draft/renamed"), "a renamed branch keeps its OKs")
		gitRepo, err := git.OpenRepository(ctx, ciRepo)
		require.NoError(t, err)
		defer gitRepo.Close()
		require.NoError(t, repo_service.DeleteBranch(ctx, user2, ciRepo, gitRepo, "draft/renamed"))
		settle()
		unittest.AssertCount(t, &anorak_model.NodeRunAsOK{CIRepoID: ciRepo.ID}, 0) // a deleted branch takes its OKs along

		require.NoError(t, release_service.CreateNewTag(ctx, user2, ciRepo, shaC, "v1", "v1"))
		settle()
		give("tag", "v1", shaC)
		require.NoError(t, release_service.CreateNewTag(ctx, user4, ciRepo, shaB, "v2", "v2"))
		settle()
		tagOK := okOn(anorak_model.RunAsOnTag, "")
		require.NotNil(t, tagOK)
		assert.Equal(t, hashAt(shaB), tagOK.Hash, "the holder's new tag moves their tag OK")
		assert.Equal(t, "v2", tagOK.Ref)
		shaG := push(user2, "main", "main", "g")
		assert.Equal(t, hashAt(shaB), hashOn(anorak_model.RunAsOnTag, ""), "a branch push leaves a tag OK")
		v2, err := repo_model.GetRelease(ctx, ciRepo.ID, "v2")
		require.NoError(t, err)
		require.NoError(t, release_service.DeleteReleaseByID(ctx, ciRepo, v2, user2, true))
		assert.Empty(t, hashOn(anorak_model.RunAsOnTag, ""), "a deleted tag takes its OK along")
		give("tag", "v1", shaC)
		require.NoError(t, release_service.CreateNewTag(ctx, user2, ciRepo, shaA, "v3", "v3"))
		settle()
		assert.Empty(t, hashOn(anorak_model.RunAsOnTag, ""), "someone else's tag clears it")

		give("branch", "main", shaG)
		moved := &repo_module.PushUpdateOptions{RefFullName: "refs/pull/1/head", OldCommitID: shaG, NewCommitID: shaA}
		notify_service.PushCommits(ctx, user2, ciRepo, moved, repo_module.NewPushCommits())
		assert.Equal(t, hashAt(shaG), hashOn(anorak_model.RunAsOnBranch, "main"), "a push to another kind of ref touches no OK")
		moved.RefFullName = git.RefNameFromBranch("main")
		notify_service.SyncPushCommits(ctx, user4, ciRepo, moved, repo_module.NewPushCommits())
		assert.Empty(t, hashOn(anorak_model.RunAsOnBranch, "main"), "a mirror's sync is nobody's push, so it clears even the holder's OK")

		require.NoError(t, db.Insert(ctx, &anorak_model.NodeRunAsOK{OwnerID: user2.ID, CIRepoID: ciRepo.ID, File: file, Node: "review", UserID: user4.ID, Hash: "old"}))
		require.NoError(t, anorak_model.BackfillNodeRunAsOKRefs(ctx))
		assert.Equal(t, "old", hashOn(anorak_model.RunAsOnBranch, "main"), "an OK from before branches is production's")
	})
}
