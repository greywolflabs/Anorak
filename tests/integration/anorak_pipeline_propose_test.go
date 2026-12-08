// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"
	issue_service "gitea.dev/services/issue"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPipelinePropose turns a branch's changeset (a change, then new files with a change) into one commit by the
// writer on a new branch and a pull request, adds one to the open pull request a branch heads, and refuses stale,
// invalid or unchanged files, a taken path, a taken or protected branch and a closed pull request.
func TestAnorakPipelinePropose(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		const file = "pipelines/build.yaml"
		const content = "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		codeRepo, ciRepo, sha := newAnorakRepos(t, user2, "propose", map[string]string{file: content, "pipelines/other.yaml": "on: push\njobs:\n  o:\n    runs-on: x\n    steps:\n      - run: o\n"})
		_, err := anorak_service.CreateTrigger(ctx, codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "build", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: file,
			Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}}}, Enabled: true,
		})
		require.NoError(t, err)
		writer := loginUser(t, user2.Name)
		blob, err := anorak_service.PipelineFileBlobID(ctx, ciRepo, sha, file)
		require.NoError(t, err)

		draft := strings.Replace(content, "    runs-on: x\n", "    runs-on: x\n    timeout-minutes: 45\n", 1)
		link := "/" + ciRepo.FullName() + "/pipelines/propose"
		update := func(content string) map[string]any {
			return map[string]any{"path": file, "op": "update", "content": content, "blob": blob}
		}
		post := func(sess *TestSession, status int, fields map[string]any, files ...map[string]any) map[string]any {
			if len(files) == 0 {
				files = []map[string]any{update(draft)}
			}
			body := map[string]any{"branch": "main", "files": files}
			maps.Copy(body, fields)
			resp := sess.MakeRequest(t, NewRequestWithJSON(t, "POST", link, body), status)
			var out map[string]any
			_ = json.Unmarshal(resp.Body.Bytes(), &out)
			return out
		}

		var check anorak_service.ProposalCheck
		resp := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": []any{update(draft)}, "check": true}), http.StatusOK)
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
		assert.Equal(t, "pipeline/build-timeout-minutes", check.Branch)
		assert.Equal(t, "ci(build): change timeout-minutes", check.Title)
		require.Len(t, check.Files, 1)
		assert.Equal(t, []string{"build"}, check.Files[0].Changed)
		assert.Equal(t, []anorak_service.ProposalTrigger{{Repo: codeRepo.FullName(), Trigger: "build", Kind: "same_branch", Ref: "main"}}, check.Files[0].Triggers)
		assert.Nil(t, check.Pull, "the default branch keeps new pull requests")

		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": []any{update(draft)}, "check": true}).SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)
		post(writer, http.StatusNotFound, map[string]any{"check": true, "branch": sha})
		gone := post(writer, http.StatusConflict, map[string]any{"check": true}, map[string]any{"path": "pipelines/missing.yaml", "op": "update", "content": draft, "blob": blob})
		assert.Equal(t, "pipelines/missing.yaml", gone["file"])
		stale := post(writer, http.StatusConflict, map[string]any{"check": true}, map[string]any{"path": file, "op": "update", "content": draft, "blob": strings.Repeat("0", 40)})
		assert.Equal(t, true, stale["stale"])
		assert.Equal(t, file, stale["file"])
		assert.Equal(t, "content", post(writer, http.StatusUnprocessableEntity, map[string]any{"check": true}, update(content))["field"])
		post(writer, http.StatusBadRequest, map[string]any{"check": true}, map[string]any{"path": "../x.yaml", "op": "create", "content": draft})
		taken := post(writer, http.StatusConflict, map[string]any{"check": true}, map[string]any{"path": "pipelines/other.yaml", "op": "create", "content": draft})
		assert.Equal(t, "pipelines/other.yaml", taken["file"], "a new file where one exists")
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{
			"branch": "main", "check": true, "files": []any{
				update(strings.Replace(draft, "    runs-on: x\n", "    needs: nope\n    runs-on: x\n", 1)),
				map[string]any{"path": "pipelines/empty.yaml", "op": "create", "content": string(anorak_service.BlankPipelineFile("pipelines/empty.yaml"))},
			},
		}), http.StatusUnprocessableEntity)
		var invalid struct {
			Errors []anorak_service.ProposalFinding `json:"errors"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &invalid))
		require.Len(t, invalid.Errors, 2)
		assert.Equal(t, file, invalid.Errors[0].File)
		assert.Equal(t, "build", invalid.Errors[0].Node)
		assert.Equal(t, anorak_service.ProposalFinding{File: "pipelines/empty.yaml", Field: "jobs", Message: "add a node first"}, invalid.Errors[1])

		gitRepo, err := git.OpenRepository(ctx, ciRepo)
		require.NoError(t, err)
		defer gitRepo.Close()
		for _, name := range []string{"", "main", "a..b", "-x", "pipeline/build-timeout-minutes/x"} {
			if name == "pipeline/build-timeout-minutes/x" {
				require.NoError(t, repo_service.CreateNewBranch(ctx, user2, ciRepo, gitRepo, "main", "pipeline/build-timeout-minutes"))
			}
			assert.Equal(t, "branch", post(writer, http.StatusUnprocessableEntity, map[string]any{"new_branch": name, "title": "t"})["field"], name)
		}
		assert.Equal(t, "title", post(writer, http.StatusUnprocessableEntity, map[string]any{"new_branch": "pipeline/x", "title": "one\ntwo"})["field"])

		opened := post(writer, http.StatusOK, map[string]any{"new_branch": "pipeline/timeout", "title": "ci(build): change timeout-minutes"})
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: ciRepo.ID, HeadBranch: "pipeline/timeout"})
		require.NoError(t, pr.LoadIssue(ctx))
		assert.Equal(t, "main", pr.BaseBranch)
		assert.Equal(t, "ci(build): change timeout-minutes", pr.Issue.Title)
		assert.Equal(t, user2.ID, pr.Issue.PosterID)
		assert.EqualValues(t, pr.Index, opened["number"])
		head, err := gitRepo.GetBranchCommit(ctx, "pipeline/timeout")
		require.NoError(t, err)
		assert.Equal(t, 1, head.ParentCount())
		parent, err := head.ParentID(0)
		require.NoError(t, err)
		assert.Equal(t, sha, parent.String(), "one commit on the branch the draft started from")
		assert.Equal(t, user2.NewGitSig().Email, head.Author.Email, "the commit is by the writer")
		assert.Equal(t, "ci(build): change timeout-minutes", head.MessageTitle())
		changed, err := gitRepo.GetFilesChangedBetween(ctx, sha, head.ID.String())
		require.NoError(t, err)
		assert.Equal(t, []string{file}, changed)
		got, err := anorak_service.ReadPipelineSource(ctx, ciRepo, head.ID.String(), file)
		require.NoError(t, err)
		assert.Equal(t, draft, string(got))
		assert.Equal(t, "branch", post(writer, http.StatusUnprocessableEntity, map[string]any{"new_branch": "pipeline/timeout", "title": "again"})["field"])

		// a new file, calling another new one, and a change to an existing file go out as one commit
		files := map[string]any{"branch": "main", "drafts": map[string]any{}, "op": "create", "path": "pipelines/new/deploy.yaml"}
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ciRepo.FullName()+"/pipelines/files", files), http.StatusOK)
		var created struct {
			Entries map[string]anorak_service.FileDraft `json:"entries"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &created))
		assert.Equal(t, anorak_service.FileDraft{Op: "create", Content: "name: deploy\n\njobs:\n"}, created.Entries["pipelines/new/deploy.yaml"])
		files["path"] = "pipelines/other.yaml"
		assert.Contains(t, writer.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ciRepo.FullName()+"/pipelines/files", files), http.StatusBadRequest).Body.String(), "exists")
		files["path"], files["op"], files["source"] = "pipelines/build.yaml/x.yaml", "create", ""
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ciRepo.FullName()+"/pipelines/files", files), http.StatusBadRequest)
		files["path"] = "pipelines/./x.yaml"
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ciRepo.FullName()+"/pipelines/files", files), http.StatusBadRequest)
		files["path"], files["op"], files["source"] = "pipelines/x.yaml", "copy", "pipelines/missing.yaml"
		assert.Contains(t, writer.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ciRepo.FullName()+"/pipelines/files", files), http.StatusBadRequest).Body.String(), "isn't a pipeline file on this branch")
		files["path"], files["op"], files["source"] = "pipelines/copy.yaml", "copy", file
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ciRepo.FullName()+"/pipelines/files", files), http.StatusOK)
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &created))
		assert.Equal(t, content, created.Entries["pipelines/copy.yaml"].Content)

		callee := "on: workflow_call\njobs:\n  d:\n    runs-on: x\n    steps:\n      - run: d\n"
		caller := "on: push\njobs:\n  go:\n    uses: ./pipelines/new/deploy.yaml\n"
		ref, err := anorak_service.ResolvePipelineRef(ctx, ciRepo, "branch", "main")
		require.NoError(t, err)
		otherBlob, err := anorak_service.PipelineFileBlobID(ctx, ciRepo, ref.Commit, "pipelines/other.yaml")
		require.NoError(t, err)
		set := []map[string]any{
			{"path": "pipelines/new/deploy.yaml", "op": "create", "content": callee},
			{"path": "pipelines/other.yaml", "op": "update", "content": caller, "blob": otherBlob},
		}
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": set, "check": true}), http.StatusOK)
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
		assert.Equal(t, "ci(pipelines): update deploy.yaml and other.yaml", check.Title)
		assert.Equal(t, "pipeline/update-2-files", check.Branch)
		post(writer, http.StatusOK, map[string]any{"new_branch": "pipeline/two", "title": check.Title}, set...)
		head, err = gitRepo.GetBranchCommit(ctx, "pipeline/two")
		require.NoError(t, err)
		changed, err = gitRepo.GetFilesChangedBetween(ctx, ref.Commit, head.ID.String())
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"pipelines/new/deploy.yaml", "pipelines/other.yaml"}, changed)
		got, err = anorak_service.ReadPipelineSource(ctx, ciRepo, head.ID.String(), "pipelines/new/deploy.yaml")
		require.NoError(t, err)
		assert.Equal(t, callee, string(got))
		pr = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: ciRepo.ID, HeadBranch: "pipeline/two"})
		require.NoError(t, pr.LoadIssue(ctx))
		assert.Equal(t, "Proposed from the Pipelines tab: adds `pipelines/new/deploy.yaml`; changes `pipelines/other.yaml` (go, o).", pr.Issue.Content)

		// pipeline/two heads that pull request, so a change and a new MCP server go onto it as one more commit
		twoHead := head.ID.String()
		otherBlob, err = anorak_service.PipelineFileBlobID(ctx, ciRepo, twoHead, "pipelines/other.yaml")
		require.NoError(t, err)
		const server = "url: https://mcp.example.com/mcp\n"
		more := []map[string]any{
			{"path": "pipelines/other.yaml", "op": "update", "content": strings.Replace(caller, "on: push", "on: [push]", 1), "blob": otherBlob},
			{"path": "mcp/slack.yaml", "op": "create", "content": server},
		}
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "pipeline/two", "files": more, "check": true}), http.StatusOK)
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
		twoPull := &anorak_service.ProposalCheckPull{Number: pr.Index, Title: pr.Issue.Title, URL: ciRepo.HTMLURL() + fmt.Sprintf("/pulls/%d", pr.Index), CanPush: true}
		assert.Equal(t, twoPull, check.Pull)
		timeout := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: ciRepo.ID, HeadBranch: "pipeline/timeout"})
		addTo := func(status int, index int64) map[string]any {
			return post(writer, status, map[string]any{"branch": "pipeline/two", "add_to_pull": index, "title": "ci(other): add slack"}, more...)
		}
		assert.Equal(t, "pull", addTo(http.StatusUnprocessableEntity, timeout.Index)["field"], "a pull request from another branch")
		assert.Equal(t, "pull", post(writer, http.StatusUnprocessableEntity, map[string]any{"add_to_pull": pr.Index, "title": "t"})["field"], "the default branch")
		added := addTo(http.StatusOK, pr.Index)
		assert.Equal(t, map[string]any{"number": float64(pr.Index), "url": twoPull.URL, "added": true}, added)
		head, err = gitRepo.GetBranchCommit(ctx, "pipeline/two")
		require.NoError(t, err)
		parent, err = head.ParentID(0)
		require.NoError(t, err)
		assert.Equal(t, twoHead, parent.String(), "one commit on top of the head it was checked at")
		assert.Equal(t, "ci(other): add slack", head.MessageTitle())
		assert.Equal(t, user2.NewGitSig().Email, head.Author.Email)
		changed, err = gitRepo.GetFilesChangedBetween(ctx, twoHead, head.ID.String())
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"pipelines/other.yaml", "mcp/slack.yaml"}, changed)
		got, err = anorak_service.ReadPipelineSource(ctx, ciRepo, head.ID.String(), "mcp/slack.yaml")
		require.NoError(t, err)
		assert.Equal(t, server, string(got))
		unittest.AssertCount(t, &issues_model.PullRequest{HeadRepoID: ciRepo.ID, HeadBranch: "pipeline/two"}, 1)

		otherBlob, err = anorak_service.PipelineFileBlobID(ctx, ciRepo, head.ID.String(), "pipelines/other.yaml")
		require.NoError(t, err)
		more = []map[string]any{{"path": "pipelines/other.yaml", "op": "update", "content": caller, "blob": otherBlob}}
		require.NoError(t, git_model.UpdateProtectBranch(ctx, ciRepo, &git_model.ProtectedBranch{RepoID: ciRepo.ID, RuleName: "pipeline/two"}, git_model.WhitelistOptions{}))
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "pipeline/two", "files": more, "check": true}), http.StatusOK)
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
		require.NotNil(t, check.Pull)
		assert.False(t, check.Pull.CanPush, "a protected branch")
		assert.Contains(t, check.Pull.Why, "protected")
		assert.Equal(t, "pull", addTo(http.StatusUnprocessableEntity, pr.Index)["field"])
		require.NoError(t, issue_service.CloseIssue(ctx, pr.Issue, user2, ""))
		assert.Contains(t, addTo(http.StatusUnprocessableEntity, pr.Index)["errorMessage"], "closed or merged")
		after, err := gitRepo.GetBranchCommitID(ctx, "pipeline/two")
		require.NoError(t, err)
		assert.Equal(t, head.ID.String(), after, "nothing added")

		require.NoError(t, git_model.UpdateProtectBranch(ctx, ciRepo, &git_model.ProtectedBranch{RepoID: ciRepo.ID, RuleName: "locked/*"}, git_model.WhitelistOptions{}))
		post(writer, http.StatusForbidden, map[string]any{"new_branch": "locked/x", "title": "t"})
		exist, err := git_model.IsBranchExist(ctx, ciRepo.ID, "locked/x")
		require.NoError(t, err)
		assert.False(t, exist, "a protected branch isn't created")
		unittest.AssertNotExistsBean(t, &issues_model.PullRequest{BaseRepoID: ciRepo.ID, HeadBranch: "locked/x"})

		_, err = db.GetEngine(ctx).Where("repo_id = ? AND type = ?", ciRepo.ID, unit_model.TypePullRequests).Delete(new(repo_model.RepoUnit))
		require.NoError(t, err)
		post(writer, http.StatusForbidden, map[string]any{"check": true})
	})
}

// TestAnorakPipelineProposeFork lets a reader of a private CI repo draft and propose through a fork of their own: the
// fork is made private on the first proposal and reused after, holds the commit on a new branch from exactly the checked
// commit, and the pull request comes from it; the CI repo gets no branch and keeps its Run as OKs. Non-readers, adding
// to a pull request and an archived fork are refused.
func TestAnorakPipelineProposeFork(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		const file = "pipelines/build.yaml"
		const content = "on: push\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		_, ciRepo, sha := newAnorakRepos(t, user2, "fork", map[string]string{file: content})
		ciRepo.IsPrivate = true
		_, err := db.GetEngine(ctx).ID(ciRepo.ID).Cols("is_private").Update(ciRepo)
		require.NoError(t, err)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ciRepo, user4, perm_model.AccessModeRead))
		for _, branch := range []string{"main", "draft/user2"} {
			require.NoError(t, db.Insert(ctx, &anorak_model.NodeRunAsOK{OwnerID: user2.ID, CIRepoID: ciRepo.ID, File: file, Node: "build", UserID: user2.ID, RefType: anorak_model.RunAsOnBranch, Ref: branch, Hash: "h"}))
		}
		reader, outsider := loginUser(t, user4.Name), loginUser(t, "user5")
		blob, err := anorak_service.PipelineFileBlobID(ctx, ciRepo, sha, file)
		require.NoError(t, err)
		draft := strings.Replace(content, "make", "make test", 1)
		base := "/" + ciRepo.FullName() + "/pipelines/"
		body := func(branch string, fields map[string]any) map[string]any {
			b := map[string]any{"branch": branch, "files": []any{map[string]any{"path": file, "op": "update", "content": draft, "blob": blob}}}
			maps.Copy(b, fields)
			return b
		}
		edit := map[string]any{"branch": "main", "file": file, "content": content, "file_ops": []any{}}

		for _, ep := range []string{"propose", "files", "edit"} {
			outsider.MakeRequest(t, NewRequestWithJSON(t, "POST", base+ep, body("main", map[string]any{"check": true})), http.StatusNotFound)
		}
		outsider.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"propose", body("main", map[string]any{"new_branch": "pipeline/x", "title": "t"})), http.StatusNotFound)
		outsider.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"propose", body("main", map[string]any{"add_to_pull": 1, "title": "t"})), http.StatusNotFound)
		reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"edit", edit), http.StatusOK)
		reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"files", map[string]any{"branch": "main", "op": "create", "path": "pipelines/new.yaml"}), http.StatusOK)

		var check anorak_service.ProposalCheck
		resp := reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"propose", body("main", map[string]any{"check": true})), http.StatusOK)
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
		assert.Equal(t, &anorak_service.ProposalFork{Repo: "user4/" + ciRepo.Name}, check.Fork)
		assert.Nil(t, check.Pull)
		assert.Equal(t, 1, check.OthersOKs, "only the OKs on the branch the change lands on")
		resp = reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"propose", body("main", map[string]any{"add_to_pull": 1, "title": "t"})), http.StatusUnprocessableEntity)
		assert.Contains(t, resp.Body.String(), "open a new one from your fork")

		var opened anorak_service.ProposalPull
		resp = reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"propose", body("main", map[string]any{"new_branch": "pipeline/test", "title": "ci(build): run the tests"})), http.StatusOK)
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &opened))
		fork := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: user4.ID, ForkID: ciRepo.ID})
		assert.Equal(t, fork.FullName(), opened.Fork)
		assert.True(t, fork.IsPrivate, "a private repo's fork stays private")
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: ciRepo.ID, Index: opened.Number})
		assert.Equal(t, fork.ID, pr.HeadRepoID)
		assert.Equal(t, "pipeline/test", pr.HeadBranch)
		assert.Equal(t, "main", pr.BaseBranch)
		forkGit, err := git.OpenRepository(ctx, fork)
		require.NoError(t, err)
		defer forkGit.Close()
		head, err := forkGit.GetBranchCommit(ctx, "pipeline/test")
		require.NoError(t, err)
		assert.Equal(t, sha, head.Parents[0].String(), "the branch starts at the checked commit")
		got, err := anorak_service.ReadPipelineSource(ctx, fork, head.ID.String(), file)
		require.NoError(t, err)
		assert.Equal(t, draft, string(got))
		exist, err := git_model.IsBranchExist(ctx, ciRepo.ID, "pipeline/test")
		require.NoError(t, err)
		assert.False(t, exist, "nothing is written to the CI repo")
		unittest.AssertCount(t, &anorak_model.NodeRunAsOK{CIRepoID: ciRepo.ID}, 2)

		resp = reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"propose", body("main", map[string]any{"new_branch": "pipeline/test", "title": "t"})), http.StatusUnprocessableEntity)
		assert.Contains(t, resp.Body.String(), `"field":"branch"`)
		ciGit, err := git.OpenRepository(ctx, ciRepo)
		require.NoError(t, err)
		defer ciGit.Close()
		require.NoError(t, repo_service.CreateNewBranch(ctx, user2, ciRepo, ciGit, "main", "dev"))
		resp = reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"propose", body("dev", map[string]any{"new_branch": "pipeline/dev", "title": "t"})), http.StatusOK)
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &opened))
		assert.Equal(t, fork.FullName(), opened.Fork, "the fork is reused")
		unittest.AssertCount(t, &repo_model.Repository{OwnerID: user4.ID, ForkID: ciRepo.ID}, 1)
		assert.Equal(t, "dev", unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: ciRepo.ID, Index: opened.Number}).BaseBranch)

		require.NoError(t, repo_model.SetArchiveRepoState(ctx, fork, true))
		resp = reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"propose", body("main", map[string]any{"check": true})), NoExpectedStatus)
		assert.Equal(t, http.StatusNotFound, resp.Code, "an archived fork takes no proposal")
		reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"edit", edit), http.StatusNotFound)
	})
}

// archivedFork gives user an archived fork of repo, so they read it but can't propose to it: the pages stay read-only.
func archivedFork(t *testing.T, user *user_model.User, repo *repo_model.Repository) {
	fork, err := repo_service.ForkRepository(t.Context(), user, user, repo_service.ForkRepoOptions{BaseRepo: repo, Name: repo.Name, SingleBranch: repo.DefaultBranch})
	require.NoError(t, err)
	require.NoError(t, repo_model.SetArchiveRepoState(t.Context(), fork, true))
}
