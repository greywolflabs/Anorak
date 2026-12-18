// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"cmp"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakSaveDraft saves drafts in dp/app-ci, dp/app's pipeline repository: user4 and user5 write both through a
// team, user2 owns dp and may add its triggers.
func TestAnorakSaveDraft(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		owner := loginUser(t, "user2")
		ownerToken := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository)
		apiAs := func(method, path string, body any, status int) {
			req := NewRequestWithJSON(t, method, path, body).AddTokenAuth(ownerToken)
			if body == nil {
				req = NewRequest(t, method, path).AddTokenAuth(ownerToken)
			}
			MakeRequest(t, req, status)
		}
		apiAs("POST", "/api/v1/orgs", map[string]any{"username": "dp"}, http.StatusCreated)
		apiAs("POST", "/api/v1/orgs/dp/repos", map[string]any{"name": "app", "auto_init": true, "readme": "Default", "default_branch": "main"}, http.StatusCreated)
		var team api.Team
		req := NewRequestWithJSON(t, "POST", "/api/v1/orgs/dp/teams", map[string]any{"name": "writers", "permission": "write", "units": []string{"repo.code", "repo.pulls"}}).AddTokenAuth(ownerToken)
		require.NoError(t, json.Unmarshal(MakeRequest(t, req, http.StatusCreated).Body.Bytes(), &team))
		for _, name := range []string{"user4", "user5"} {
			apiAs("PUT", fmt.Sprintf("/api/v1/teams/%d/members/%s", team.ID, name), nil, http.StatusNoContent)
		}
		apiAs("PUT", fmt.Sprintf("/api/v1/teams/%d/repos/dp/app", team.ID), nil, http.StatusNoContent)
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "dp", LowerName: "app"})
		store := linkedPipelineRepo(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), code)
		apiAs("PUT", fmt.Sprintf("/api/v1/teams/%d/repos/dp/app-ci", team.ID), nil, http.StatusNoContent)
		user4, user5 := loginUser(t, "user4"), loginUser(t, "user5")
		const valid = "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		apiAs("POST", "/api/v1/repos/dp/app-ci/contents/pipelines/live.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(valid))}, http.StatusCreated)
		gitRepo, err := git.OpenRepository(ctx, store)
		require.NoError(t, err)
		defer gitRepo.Close()

		const broken = "on: workflow_call\njobs:\n  build:\n    steps: []\n"
		save := func(s *TestSession, branch string, status int, files ...map[string]any) map[string]any {
			resp := s.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/draft", map[string]any{"branch": branch, "files": files}), status)
			out := map[string]any{}
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
			return out
		}
		head := func(branch string) string {
			id, err := gitRepo.GetBranchCommitID(ctx, branch)
			if err != nil {
				return ""
			}
			return id
		}
		blob := func(branch, p string) string {
			b, err := anorak_service.PipelineFileBlobID(ctx, store, head(branch), p)
			require.NoError(t, err)
			return b
		}
		shownRef := func(s *TestSession, query string) string {
			doc := NewHTMLParser(t, s.MakeRequest(t, NewRequest(t, "GET", "/dp/app/pipelines"+query), http.StatusOK).Body)
			kept := doc.Find("[data-testid=kept-in]")
			if kept.Length() == 1 && kept.Find("b.tw-font-mono").Length() == 0 {
				return "main" // Kept in names only a ref other than the default branch
			}
			return strings.TrimSpace(doc.Find(".pb-hchip b.tw-font-mono").Last().Text())
		}
		count := func(bean any) int64 {
			n, err := db.GetEngine(ctx).Count(bean)
			require.NoError(t, err)
			return n
		}
		runs, actionRuns, oks := count(new(anorak_model.Run)), count(new(actions_model.ActionRun)), count(new(anorak_model.NodeRunAsOK))

		t.Run("SaveFromProduction", func(t *testing.T) {
			production := head("main")
			out := save(user4, "main", http.StatusOK, map[string]any{"path": "pipelines/build.yaml", "op": "create", "content": valid})
			assert.Equal(t, "drafts/4", out["branch"])
			commit, err := gitRepo.GetCommit(ctx, head("drafts/4"))
			require.NoError(t, err)
			assert.Equal(t, "Save draft: pipelines/build.yaml", commit.MessageTitle())
			assert.Equal(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}).GetEmail(), commit.Author.Email)
			require.Equal(t, 1, commit.ParentCount())
			parent, _ := commit.ParentID(0)
			assert.Equal(t, production, parent.String())
			assert.Equal(t, production, head("main"), "production stays")
			out = save(user4, "main", http.StatusConflict, map[string]any{"path": "pipelines/other.yaml", "op": "create", "content": valid})
			assert.Equal(t, true, out["draft_exists"])
		})

		t.Run("SaveOnDraft", func(t *testing.T) {
			before := head("drafts/4")
			stale := map[string]any{"path": "pipelines/build.yaml", "op": "update", "content": broken, "blob": "0000000000000000000000000000000000000000"}
			assert.Equal(t, true, save(user4, "drafts/4", http.StatusConflict, stale)["stale"])
			save(user4, "drafts/4", http.StatusOK, map[string]any{"path": "pipelines/build.yaml", "op": "update", "content": broken, "blob": blob("drafts/4", "pipelines/build.yaml")})
			commit, err := gitRepo.GetCommit(ctx, head("drafts/4"))
			require.NoError(t, err)
			parent, _ := commit.ParentID(0)
			assert.Equal(t, before, parent.String(), "one commit on the page's head, saved though it doesn't validate")
			save(user4, "drafts/4", http.StatusOK, map[string]any{"path": "pipelines/build.yaml", "op": "update", "content": valid, "blob": blob("drafts/4", "pipelines/build.yaml")})
			save(user4, "drafts/5", http.StatusNotFound, map[string]any{"path": "pipelines/x.yaml", "op": "create", "content": valid})
		})

		t.Run("MarksAndTags", func(t *testing.T) {
			changed := strings.Replace(valid, "      - run: make\n", "      - run: make\n      - run: make lint\n", 1) + "  review:\n    needs: build\n    runs-on: x\n    steps:\n      - run: true\n"
			save(user4, "drafts/4", http.StatusOK, map[string]any{"path": "pipelines/live.yaml", "op": "update", "content": changed, "blob": blob("drafts/4", "pipelines/live.yaml")})
			doc := NewHTMLParser(t, user4.MakeRequest(t, NewRequest(t, "GET", "/dp/app/pipelines?ref_type=branch&ref=drafts/4&file=pipelines/live.yaml"), http.StatusOK).Body)
			raw, _ := doc.Find("#pipeline-graph").Attr("data-graph")
			var graph struct {
				Marks anorak_service.DraftMarks `json:"marks"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &graph))
			assert.Equal(t, map[string]string{"build": "changed", "review": "new"}, graph.Marks.Nodes)
			tags := func(s *TestSession) string {
				doc := NewHTMLParser(t, s.MakeRequest(t, NewRequest(t, "GET", "/dp/app/pipelines?file=pipelines/live.yaml"), http.StatusOK).Body)
				return doc.Find(".pb-file-list").Text()
			}
			assert.NotContains(t, tags(user4), "draft", "a draft from before isn't listed: it's offered on the live version")
			assert.Equal(t, tags(user5), tags(user4), "the list is the live version's for everyone")
		})

		t.Run("UpdateDraft", func(t *testing.T) {
			update := func(choices map[string]string, status int) map[string]any {
				resp := user4.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/draft/update", map[string]any{"head": head("drafts/4"), "choices": choices}), status)
				out := map[string]any{}
				require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
				return out
			}
			moved := func() bool {
				d, err := anorak_service.ReadDraft(ctx, store, "drafts/4")
				require.NoError(t, err)
				return d.ProductionMoved()
			}
			assert.False(t, moved())
			apiAs("POST", "/api/v1/repos/dp/app-ci/contents/pipelines/extra.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(valid))}, http.StatusCreated)
			assert.True(t, moved())
			mine := head("drafts/4")
			update(nil, http.StatusOK)
			commit, err := gitRepo.GetCommit(ctx, head("drafts/4"))
			require.NoError(t, err)
			require.Equal(t, 2, commit.ParentCount(), "a merge of the draft and production")
			first, _ := commit.ParentID(0)
			assert.Equal(t, mine, first.String())
			blob("drafts/4", "pipelines/extra.yaml")
			assert.False(t, moved())

			live := blob("main", "pipelines/live.yaml")
			theirs := strings.Replace(valid, "run: make\n", "run: make all\n", 1)
			apiAs("PUT", "/api/v1/repos/dp/app-ci/contents/pipelines/live.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(theirs)), "sha": live}, http.StatusOK)
			out := update(nil, http.StatusConflict)
			assert.Equal(t, []any{"pipelines/live.yaml"}, out["conflicts"])
			before := head("drafts/4")
			update(map[string]string{"pipelines/live.yaml": "bogus"}, http.StatusConflict)
			assert.Equal(t, before, head("drafts/4"), "nothing changes until each file has a choice")
			update(map[string]string{"pipelines/live.yaml": "production"}, http.StatusOK)
			assert.Equal(t, blob("main", "pipelines/live.yaml"), blob("drafts/4", "pipelines/live.yaml"))
		})

		t.Run("EachSeesTheirOwn", func(t *testing.T) {
			assert.Equal(t, "main", shownRef(user4, ""), "pages open on the live version, a draft from before offered there")
			assert.Equal(t, "main", shownRef(user5, ""))
			doc := NewHTMLParser(t, user5.MakeRequest(t, NewRequest(t, "GET", "/dp/app/pipelines?ref_type=branch&ref=drafts/4"), http.StatusOK).Body)
			assert.Equal(t, 1, doc.Find(`[data-testid="draft-read-only"]`).Length(), "someone else's draft is read-only")
			theirs := head("drafts/4")
			save(user5, "main", http.StatusOK, map[string]any{"path": "pipelines/lint.yaml", "op": "create", "content": valid})
			assert.Equal(t, theirs, head("drafts/4"))
		})

		t.Run("NothingStarts", func(t *testing.T) {
			assert.Equal(t, runs, count(new(anorak_model.Run)))
			assert.Equal(t, actionRuns, count(new(actions_model.ActionRun)))
			assert.Equal(t, oks, count(new(anorak_model.NodeRunAsOK)))
		})

		t.Run("ProposeTheDraft", func(t *testing.T) {
			save(owner, "main", http.StatusOK, map[string]any{"path": "pipelines/deploy.yaml", "op": "create", "content": valid})

			var check anorak_service.ProposalCheck
			resp := owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/promote", map[string]any{"check": true}), http.StatusOK)
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
			require.Len(t, check.Files, 1)
			assert.Equal(t, "pipelines/deploy.yaml", check.Files[0].Path)
			assert.Equal(t, valid, *check.Files[0].Content)
			assert.Equal(t, "main", check.Base)
			owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/propose", map[string]any{"branch": "drafts/2", "draft": true, "title": "Deploy"}), http.StatusNotFound)
		})

		t.Run("Discard", func(t *testing.T) {
			save(user5, "drafts/5", http.StatusOK, map[string]any{"path": "pipelines/lint.yaml", "op": "update", "content": valid + "# x\n", "blob": blob("drafts/5", "pipelines/lint.yaml")})
			discard := func(h string, status int) {
				user5.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/draft/discard", map[string]any{"head": h}), status)
			}
			discard("0000000000000000000000000000000000000000", http.StatusConflict)
			assert.NotEmpty(t, head("drafts/5"))
			discard(head("drafts/5"), http.StatusOK)
			assert.Empty(t, head("drafts/5"))
			assert.NotEmpty(t, head("drafts/4"))
			assert.Equal(t, "main", shownRef(user5, ""))
		})

		promote := func(s *TestSession, body map[string]any, status int) map[string]any {
			resp := s.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/promote", body), status)
			out := map[string]any{}
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
			return out
		}
		promotedByYou := func(s *TestSession) bool {
			doc := NewHTMLParser(t, s.MakeRequest(t, NewRequest(t, "GET", "/dp/app/pipelines?ref_type=branch&ref=main&file=pipelines/live.yaml"), http.StatusOK).Body)
			raw, _ := doc.Find("#pb-live-data").Attr("data-live")
			var live struct {
				SavedByYou bool `json:"saved_by_you"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &live))
			return live.SavedByYou
		}

		t.Run("Promote", func(t *testing.T) {
			assert.Equal(t, true, promote(user4, map[string]any{"check": true}, http.StatusOK)["ask"], "saves drafts, doesn't promote: asks")
			var check anorak_service.ProposalCheck
			resp := owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/promote", map[string]any{"check": true}), http.StatusOK)
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
			draft, production := head("drafts/2"), head("main")
			assert.Equal(t, draft, check.Head)
			assert.Equal(t, "main", check.Base)
			assert.NotEmpty(t, check.Title, "the note's suggestion")
			assert.Equal(t, true, promote(owner, map[string]any{"head": production, "note": "x"}, http.StatusConflict)["stale"])

			out := promote(owner, map[string]any{"head": draft, "note": "Deploy pipeline"}, http.StatusOK)
			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: store.ID, HeadBranch: "drafts/2", BaseBranch: "main"})
			assert.EqualValues(t, pr.Index, out["number"])
			assert.True(t, pr.HasMerged)
			commit, err := gitRepo.GetCommit(ctx, head("main"))
			require.NoError(t, err)
			require.Equal(t, 1, commit.ParentCount(), "squashed: one new commit on production")
			parent, _ := commit.ParentID(0)
			assert.Equal(t, production, parent.String())
			assert.Equal(t, "Deploy pipeline", commit.MessageTitle())
			assert.Equal(t, blob("main", "pipelines/deploy.yaml"), func() string {
				b, err := anorak_service.PipelineFileBlobID(ctx, store, draft, "pipelines/deploy.yaml")
				require.NoError(t, err)
				return b
			}())
			assert.Empty(t, head("drafts/2"), "the draft is gone")
			assert.True(t, promotedByYou(owner))
		})

		t.Run("PromoteChecksFirst", func(t *testing.T) {
			save(owner, "main", http.StatusOK, map[string]any{"path": "pipelines/empty.yaml", "op": "create", "content": "on: workflow_call\njobs: {}\n"})
			out := promote(owner, map[string]any{"head": head("drafts/2")}, http.StatusUnprocessableEntity)
			assert.NotEmpty(t, out["errors"], "a new pipeline needs a node")
			save(owner, "drafts/2", http.StatusOK, map[string]any{"path": "pipelines/empty.yaml", "op": "update", "content": broken, "blob": blob("drafts/2", "pipelines/empty.yaml")})
			out = promote(owner, map[string]any{"check": true}, http.StatusUnprocessableEntity)
			assert.NotEmpty(t, out["errors"])
			unittest.AssertNotExistsBean(t, &issues_model.PullRequest{BaseRepoID: store.ID, HeadBranch: "drafts/2"}, unittest.Cond("has_merged = ?", false))
			owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/draft/discard", map[string]any{"head": head("drafts/2")}), http.StatusOK)
		})

		t.Run("PromoteAfterUpdate", func(t *testing.T) {
			adminsPutLive(t, store, false)
			assert.Equal(t, true, promote(user4, map[string]any{"check": true}, http.StatusConflict)["behind"])
			assert.Equal(t, true, promote(user4, map[string]any{"head": head("drafts/4")}, http.StatusConflict)["behind"])
			user4.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/draft/update", map[string]any{"head": head("drafts/4")}), http.StatusOK)
			var check anorak_service.ProposalCheck
			resp := user4.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/promote", map[string]any{"check": true}), http.StatusOK)
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
			production := head("main")
			promote(user4, map[string]any{"head": check.Head, "note": " "}, http.StatusOK)
			commit, err := gitRepo.GetCommit(ctx, head("main"))
			require.NoError(t, err)
			require.Equal(t, 1, commit.ParentCount())
			parent, _ := commit.ParentID(0)
			assert.Equal(t, production, parent.String())
			assert.Equal(t, check.Title, commit.MessageTitle(), "an empty note takes the suggested title")
			assert.Empty(t, head("drafts/4"))
			blob("main", "pipelines/build.yaml")
		})

		t.Run("MergedInTheStore", func(t *testing.T) {
			adminsPutLive(t, store, true)
			save(user5, "main", http.StatusOK, map[string]any{"path": "pipelines/lint.yaml", "op": "create", "content": valid})
			promote(user5, map[string]any{"head": head("drafts/5"), "note": "Lint", "reviewers": []int64{2}}, http.StatusOK)
			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: store.ID, HeadBranch: "drafts/5", BaseBranch: "main"}, unittest.Cond("has_merged = ?", false))
			testPullMerge(t, owner, "dp", "app-ci", strconv.FormatInt(pr.Index, 10), MergeOptions{Style: repo_model.MergeStyleSquash, HeadCommitID: head("drafts/5")})
			assert.Empty(t, head("drafts/5"), "merging the draft's pull request is the same as Promote")
		})
	})
}

// TestAnorakUnsavedChanges keeps unsaved changes on the server in du/app-ci, du/app's pipeline repository, where
// user4 and user5 save their own drafts through a team and user2 owns du.
func TestAnorakUnsavedChanges(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		owner := loginUser(t, "user2")
		ownerToken := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository)
		as := func(token, method, path string, body any, status int) map[string]any {
			req := NewRequest(t, method, path).AddTokenAuth(token)
			if body != nil {
				req = NewRequestWithJSON(t, method, path, body).AddTokenAuth(token)
			}
			out := map[string]any{}
			if b := MakeRequest(t, req, status).Body.Bytes(); len(b) > 0 {
				require.NoError(t, json.Unmarshal(b, &out))
			}
			return out
		}
		as(ownerToken, "POST", "/api/v1/orgs", map[string]any{"username": "du"}, http.StatusCreated)
		as(ownerToken, "POST", "/api/v1/orgs/du/repos", map[string]any{"name": "app", "auto_init": true, "readme": "Default", "default_branch": "main"}, http.StatusCreated)
		var team api.Team
		req := NewRequestWithJSON(t, "POST", "/api/v1/orgs/du/teams", map[string]any{"name": "writers", "permission": "write", "units": []string{"repo.code", "repo.pulls"}}).AddTokenAuth(ownerToken)
		require.NoError(t, json.Unmarshal(MakeRequest(t, req, http.StatusCreated).Body.Bytes(), &team))
		for _, name := range []string{"user4", "user5"} {
			as(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/members/%s", team.ID, name), nil, http.StatusNoContent)
		}
		as(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/repos/du/app", team.ID), nil, http.StatusNoContent)
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "du", LowerName: "app"})
		store := linkedPipelineRepo(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), code)
		as(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/repos/du/app-ci", team.ID), nil, http.StatusNoContent)
		const valid = "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		as(ownerToken, "POST", "/api/v1/repos/du/app-ci/contents/pipelines/live.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(valid))}, http.StatusCreated)
		gitRepo, err := git.OpenRepository(ctx, store)
		require.NoError(t, err)
		defer gitRepo.Close()
		head := func(branch string) string {
			id, err := gitRepo.GetBranchCommitID(ctx, branch)
			if err != nil {
				return ""
			}
			return id
		}
		main := head("main")
		liveBlob, err := anorak_service.PipelineFileBlobID(ctx, store, main, "pipelines/live.yaml")
		require.NoError(t, err)
		user4, user5 := loginUser(t, "user4"), loginUser(t, "user5")
		token4 := getTokenForLoggedInUser(t, user4, auth_model.AccessTokenScopeWriteRepository)
		token5 := getTokenForLoggedInUser(t, user5, auth_model.AccessTokenScopeWriteRepository)
		const rows = "/api/v1/repos/du/app-ci/pipelines/unsaved"
		live := rows + "/files/pipelines/live.yaml"
		edit := func(content string) map[string]any {
			return map[string]any{"path": "pipelines/live.yaml", "op": "update", "content": content, "blob": liveBlob}
		}

		var liveVersion int64
		t.Run("TwoTabs", func(t *testing.T) {
			put := func(version int64, content string, status int) (row api.PipelineUnsaved) {
				req := NewRequestWithJSON(t, "PUT", live, map[string]any{"version": version, "base": main, "files": []any{edit(content)}}).AddTokenAuth(token4)
				if b := MakeRequest(t, req, status).Body.Bytes(); status == http.StatusOK {
					require.NoError(t, json.Unmarshal(b, &row))
				}
				return row
			}
			first := put(0, valid+"# one\n", http.StatusOK)
			assert.False(t, first.KeptUntil.IsZero())
			second := put(first.Version, valid+"# two\n", http.StatusOK)
			assert.Greater(t, second.Version, first.Version)

			var conflict struct {
				Current struct {
					Unsaved api.PipelineUnsaved `json:"unsaved"`
				} `json:"current"`
			}
			req := NewRequestWithJSON(t, "PUT", live, map[string]any{"version": first.Version, "base": main, "files": []any{edit(valid + "# other tab\n")}}).AddTokenAuth(token4)
			require.NoError(t, json.Unmarshal(MakeRequest(t, req, http.StatusConflict).Body.Bytes(), &conflict))
			assert.Equal(t, second.Version, conflict.Current.Unsaved.Version, "the stored copy comes back to offer both")
			require.Len(t, conflict.Current.Unsaved.Files, 1)
			assert.Equal(t, valid+"# two\n", conflict.Current.Unsaved.Files[0].Content)
			as(token4, "DELETE", fmt.Sprintf("%s?version=%d", live, first.Version), nil, http.StatusConflict)

			var list api.PipelineUnsavedList
			require.NoError(t, json.Unmarshal(MakeRequest(t, NewRequest(t, "GET", rows).AddTokenAuth(token4), http.StatusOK).Body.Bytes(), &list))
			require.Len(t, list.Unsaved, 1)
			require.Len(t, list.Unsaved[0].Files, 1)
			assert.Empty(t, list.Unsaved[0].Files[0].Content, "a list leaves the text out")
			assert.Empty(t, as(token5, "GET", rows, nil, http.StatusOK)["unsaved"], "nobody else sees them")
			as(token5, "GET", live, nil, http.StatusNotFound)
			as(token5, "DELETE", fmt.Sprintf("%s?version=%d", live, second.Version), nil, http.StatusNoContent) // user5 has none there: nothing happens

			as(token4, "DELETE", fmt.Sprintf("%s?version=%d", live, second.Version), nil, http.StatusNoContent)
			again := put(0, valid+"# again\n", http.StatusOK)
			put(second.Version, valid+"# tab from before the discard\n", http.StatusConflict)
			liveVersion = again.Version
			as(token4, "GET", live, nil, http.StatusOK)
		})

		t.Run("Checks", func(t *testing.T) {
			put := func(files []any, status int) {
				as(token4, "PUT", rows+"/files/pipelines/checks.yaml", map[string]any{"version": 0, "base": main, "files": files}, status)
			}
			stale := edit(valid)
			stale["blob"] = "0000000000000000000000000000000000000000"
			put([]any{stale}, http.StatusUnprocessableEntity)
			put([]any{map[string]any{"path": ".gitea/workflows/ci.yaml", "op": "create", "content": valid}}, http.StatusUnprocessableEntity)
			big := strings.Repeat("#", 1024*1024+1)
			put([]any{map[string]any{"path": "pipelines/big.yaml", "op": "create", "content": big}}, http.StatusUnprocessableEntity)
			many := make([]any, 0, anorak_service.MaxUnsavedFiles+1)
			for i := range anorak_service.MaxUnsavedFiles + 1 {
				many = append(many, map[string]any{"path": fmt.Sprintf("pipelines/p%d.yaml", i), "op": "create", "content": valid})
			}
			put(many, http.StatusUnprocessableEntity)
			heavy := make([]any, 0, 6)
			for i := range 6 {
				heavy = append(heavy, map[string]any{"path": fmt.Sprintf("pipelines/h%d.yaml", i), "op": "create", "content": strings.Repeat("#", 1000*1000)})
			}
			put(heavy, http.StatusUnprocessableEntity)
			put([]any{map[string]any{"path": "pipelines/live.yaml", "op": "create", "content": valid}}, http.StatusUnprocessableEntity)
			put([]any{map[string]any{"path": "pipelines/live.yaml", "op": "rename", "from": "pipelines/gone.yaml", "content": valid, "blob": liveBlob}}, http.StatusUnprocessableEntity)

			defer test.MockVariableValue(&anorak_service.MaxUnsavedRows, 2)()
			var checks api.PipelineUnsaved
			req := NewRequestWithJSON(t, "PUT", rows+"/files/pipelines/checks.yaml", map[string]any{"version": 0, "base": main, "files": []any{map[string]any{"path": "pipelines/checks.yaml", "op": "create", "content": valid}}}).AddTokenAuth(token4)
			require.NoError(t, json.Unmarshal(MakeRequest(t, req, http.StatusOK).Body.Bytes(), &checks))
			as(token4, "PUT", rows+"/files/pipelines/third.yaml", map[string]any{"version": 0, "base": main, "files": []any{map[string]any{"path": "pipelines/third.yaml", "op": "create", "content": valid}}}, http.StatusForbidden)
			as(token4, "DELETE", fmt.Sprintf("%s/files/pipelines/checks.yaml?version=%d", rows, checks.Version), nil, http.StatusNoContent)
		})

		t.Run("Archived", func(t *testing.T) {
			as(ownerToken, "PATCH", "/api/v1/repos/du/app-ci", map[string]any{"archived": true}, http.StatusOK)
			as(token4, "GET", live, nil, http.StatusOK)
			as(token4, "PUT", live, map[string]any{"version": liveVersion, "base": main, "files": []any{edit(valid)}}, http.StatusForbidden)
			as(ownerToken, "PATCH", "/api/v1/repos/du/app-ci", map[string]any{"archived": false}, http.StatusOK)
		})

		t.Run("AccessRevoked", func(t *testing.T) {
			as(ownerToken, "DELETE", fmt.Sprintf("/api/v1/teams/%d/members/user4", team.ID), nil, http.StatusNoContent)
			as(token4, "GET", live, nil, http.StatusNotFound)
			as(token4, "PUT", live, map[string]any{"version": liveVersion, "base": main, "files": []any{edit(valid)}}, http.StatusNotFound)
			user4.MakeRequest(t, NewRequest(t, "GET", "/du/app-ci/pipelines/unsaved"), http.StatusNotFound)
			as(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/members/user4", team.ID), nil, http.StatusNoContent)
			as(token4, "DELETE", fmt.Sprintf("%s?version=%d", live, liveVersion), nil, http.StatusNoContent)
		})

		t.Run("OldDraft", func(t *testing.T) {
			resp := user5.MakeRequest(t, NewRequestWithJSON(t, "POST", "/du/app-ci/pipelines/draft", map[string]any{"branch": "main", "files": []any{
				map[string]any{"path": "pipelines/new.yaml", "op": "create", "content": valid},
				edit(valid + "# from the draft\n"),
			}}), http.StatusOK)
			require.Contains(t, resp.Body.String(), "drafts/5")
			web := func(method, path string, body any, status int) map[string]any {
				req := NewRequest(t, method, path)
				if body != nil {
					req = NewRequestWithJSON(t, method, path, body)
				}
				out := map[string]any{}
				require.NoError(t, json.Unmarshal(user5.MakeRequest(t, req, status).Body.Bytes(), &out))
				return out
			}
			var offered anorak_service.UnsavedList
			require.NoError(t, json.Unmarshal(user5.MakeRequest(t, NewRequest(t, "GET", "/du/app-ci/pipelines/unsaved"), http.StatusOK).Body.Bytes(), &offered))
			require.NotNil(t, offered.OldDraft)
			assert.Equal(t, head("drafts/5"), offered.OldDraft.Head)
			assert.Len(t, offered.OldDraft.Changes, 2)

			web("POST", "/du/app-ci/pipelines/unsaved/old-draft/import", map[string]any{"head": main}, http.StatusConflict)
			var imported struct {
				Unsaved []anorak_service.Unsaved `json:"unsaved"`
			}
			resp = user5.MakeRequest(t, NewRequestWithJSON(t, "POST", "/du/app-ci/pipelines/unsaved/old-draft/import", map[string]any{"head": offered.OldDraft.Head}), http.StatusOK)
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &imported))
			require.Len(t, imported.Unsaved, 2)
			i := slices.IndexFunc(imported.Unsaved, func(u anorak_service.Unsaved) bool { return u.Path == "pipelines/new.yaml" })
			require.GreaterOrEqual(t, i, 0)
			list := web("GET", "/du/app-ci/pipelines/unsaved", nil, http.StatusOK)
			assert.Nil(t, list["old_draft"], "offered once")
			assert.Len(t, list["unsaved"], 2)
			assert.NotEmpty(t, head("drafts/5"), "the branch stays while its changes are unsaved")

			web("POST", "/du/app-ci/pipelines/unsaved/discard", map[string]any{"path": "pipelines/new.yaml", "version": imported.Unsaved[i].Version}, http.StatusOK)
			assert.NotEmpty(t, head("drafts/5"), "one imported file is still unsaved")
			_, err := db.GetEngine(ctx).Table("anorak_pipeline_unsaved").Where("repo_id = ? AND user_id = 5", store.ID).Update(map[string]any{"updated": 1})
			require.NoError(t, err)
			require.NoError(t, anorak_service.SweepUnsaved(ctx))
			assert.Empty(t, web("GET", "/du/app-ci/pipelines/unsaved", nil, http.StatusOK)["unsaved"], "kept 90 days untouched")
			assert.Empty(t, head("drafts/5"), "the last imported change gone removes the old branch")
			unittest.AssertNotExistsBean(t, &anorak_model.PipelineUnsavedImport{RepoID: store.ID, UserID: 5})
		})

		t.Run("OldDraftWithPull", func(t *testing.T) {
			user5.MakeRequest(t, NewRequestWithJSON(t, "POST", "/du/app-ci/pipelines/draft", map[string]any{"branch": "main", "files": []any{
				map[string]any{"path": "pipelines/pulled.yaml", "op": "create", "content": valid},
			}}), http.StatusOK)
			as(ownerToken, "POST", "/api/v1/repos/du/app-ci/pulls", map[string]any{"head": "drafts/5", "base": "main", "title": "Pulled"}, http.StatusCreated)
			out := map[string]any{}
			require.NoError(t, json.Unmarshal(user5.MakeRequest(t, NewRequest(t, "GET", "/du/app-ci/pipelines/unsaved"), http.StatusOK).Body.Bytes(), &out))
			assert.Nil(t, out["old_draft"], "a draft with an open pull request is never offered")
			as(token5, "POST", rows+"/old-draft", map[string]any{"head": head("drafts/5")}, http.StatusForbidden)
			as(token5, "DELETE", rows+"/old-draft?head="+head("drafts/5"), nil, http.StatusForbidden)
			assert.NotEmpty(t, head("drafts/5"))
		})

		t.Run("OldDraftTooLarge", func(t *testing.T) {
			huge := valid + strings.Repeat("#", 1024*1024) + "\n"
			as(token4, "POST", "/api/v1/repos/du/app-ci/contents/pipelines/huge.yaml", map[string]any{"branch": "main", "new_branch": "drafts/4", "content": base64.StdEncoding.EncodeToString([]byte(huge))}, http.StatusCreated)
			as(token4, "POST", rows+"/old-draft", map[string]any{"head": head("drafts/4")}, http.StatusUnprocessableEntity)
			assert.Empty(t, as(token4, "GET", rows, nil, http.StatusOK)["unsaved"])
			assert.NotEmpty(t, head("drafts/4"), "a refused import keeps the branch")
		})
	})
}

// TestAnorakSaveUnsaved saves unsaved changes in ds/app-ci, ds/app's pipeline repository: user2 owns ds and may put
// changes live.
func TestAnorakSaveUnsaved(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		owner := loginUser(t, "user2")
		token := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository)
		call := func(method, path string, body any, status int, out any) {
			req := NewRequest(t, method, path).AddTokenAuth(token)
			if body != nil {
				req = NewRequestWithJSON(t, method, path, body).AddTokenAuth(token)
			}
			if b := MakeRequest(t, req, status).Body.Bytes(); out != nil {
				require.NoError(t, json.Unmarshal(b, out))
			}
		}
		call("POST", "/api/v1/orgs", map[string]any{"username": "ds"}, http.StatusCreated, nil)
		call("POST", "/api/v1/orgs/ds/repos", map[string]any{"name": "app", "auto_init": true, "readme": "Default", "default_branch": "main"}, http.StatusCreated, nil)
		var team api.Team
		call("POST", "/api/v1/orgs/ds/teams", map[string]any{"name": "promoters", "permission": "write", "units": []string{"repo.code", "repo.pulls"}}, http.StatusCreated, &team)
		call("PUT", fmt.Sprintf("/api/v1/teams/%d/members/user4", team.ID), nil, http.StatusNoContent, nil)
		call("PUT", fmt.Sprintf("/api/v1/teams/%d/repos/ds/app", team.ID), nil, http.StatusNoContent, nil)
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "ds", LowerName: "app"})
		store := linkedPipelineRepo(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), code)
		call("PUT", fmt.Sprintf("/api/v1/teams/%d/repos/ds/app-ci", team.ID), nil, http.StatusNoContent, nil)
		const valid = "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		call("POST", "/api/v1/repos/ds/app-ci/contents/pipelines/live.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(valid))}, http.StatusCreated, nil)
		gitRepo, err := git.OpenRepository(ctx, store)
		require.NoError(t, err)
		defer gitRepo.Close()
		mainHead := func() string {
			id, err := gitRepo.GetBranchCommitID(ctx, "main")
			require.NoError(t, err)
			return id
		}
		production := func() string {
			content, err := anorak_service.ReadPipelineSource(ctx, store, mainHead(), "pipelines/live.yaml")
			require.NoError(t, err)
			return string(content)
		}
		const rows = "/api/v1/repos/ds/app-ci/pipelines/unsaved"
		keep := func(content string) api.PipelineUnsaved {
			head := mainHead()
			blob, err := anorak_service.PipelineFileBlobID(ctx, store, head, "pipelines/live.yaml")
			require.NoError(t, err)
			var row api.PipelineUnsaved
			call("PUT", rows+"/files/pipelines/live.yaml", map[string]any{"version": 0, "base": head, "files": []any{
				map[string]any{"path": "pipelines/live.yaml", "op": "update", "content": content, "blob": blob},
			}}, http.StatusOK, &row)
			return row
		}
		pick := func(row api.PipelineUnsaved) map[string]any {
			return map[string]any{"rows": []any{map[string]any{"path": row.Path, "version": row.Version}}}
		}

		var saved api.PipelineSaved
		t.Run("SaveAndUndo", func(t *testing.T) {
			before := mainHead()
			row := keep(valid + "# saved\n")
			var check api.PipelineUnsavedCheck
			call("POST", rows+"/check", pick(row), http.StatusOK, &check)
			assert.True(t, check.CanSave, check.Why)
			assert.Equal(t, before, check.Head)
			require.Len(t, check.Files, 1)

			call("POST", rows+"/save", pick(row), http.StatusOK, &saved)
			assert.Equal(t, before, saved.Previous)
			assert.Empty(t, saved.NextPush, "no code repository runs it")
			assert.Equal(t, saved.Commit, mainHead())
			assert.Equal(t, valid+"# saved\n", production())
			assert.Positive(t, saved.Version)
			var list api.PipelineUnsavedList
			call("GET", rows, nil, http.StatusOK, &list)
			assert.Empty(t, list.Unsaved, "saved changes leave the unsaved ones")
			call("POST", rows+"/save", pick(row), http.StatusConflict, nil)

			var undone api.PipelinePromotion
			call("POST", "/api/v1/repos/ds/app-ci/pipelines/undo", map[string]any{"commit": saved.Commit}, http.StatusOK, &undone)
			assert.False(t, undone.Waiting)
			assert.Equal(t, valid, production())
			call("POST", "/api/v1/repos/ds/app-ci/pipelines/undo", map[string]any{"commit": saved.Commit}, http.StatusConflict, nil)
		})

		t.Run("NextPushInLinkedRepo", func(t *testing.T) {
			row := keep("on:\n  push:\n    branches: [main]\n" + strings.TrimPrefix(valid, "on: workflow_call\n"))
			var s api.PipelineSaved
			call("POST", rows+"/save", pick(row), http.StatusOK, &s)
			assert.Empty(t, s.NextPush, "the pipeline repository runs none of its pipelines itself")
			assert.Equal(t, map[string][]*api.PipelineNextPush{"pipelines/live.yaml": {{Repo: "ds/app", Branch: "main"}}}, s.NextPushIn, "the linking code repository's next push to main runs it")
			call("POST", "/api/v1/repos/ds/app-ci/pipelines/undo", map[string]any{"commit": s.Commit}, http.StatusOK, nil)
		})

		t.Run("HeadMoved", func(t *testing.T) {
			row := keep(valid + "# mine\n")
			blob, err := anorak_service.PipelineFileBlobID(ctx, store, mainHead(), "pipelines/live.yaml")
			require.NoError(t, err)
			call("PUT", "/api/v1/repos/ds/app-ci/contents/pipelines/live.yaml", map[string]any{"sha": blob, "content": base64.StdEncoding.EncodeToString([]byte(valid + "# theirs\n"))}, http.StatusOK, nil)
			var moved api.AgentError
			call("POST", rows+"/save", pick(row), http.StatusConflict, &moved)
			assert.Equal(t, "moved", moved.Error)
			assert.Contains(t, fmt.Sprint(moved.Current["files"]), "# theirs")
			assert.Equal(t, valid+"# theirs\n", production(), "nothing was saved")
			call("DELETE", fmt.Sprintf("%s/files/pipelines/live.yaml?version=%d", rows, row.Version), nil, http.StatusNoContent, nil)
		})

		t.Run("ReviewRule", func(t *testing.T) {
			rule := &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "main", RequiredApprovals: 1}
			require.NoError(t, git_model.UpdateProtectBranch(ctx, store, rule, git_model.WhitelistOptions{}))
			defer func() { require.NoError(t, git_model.DeleteProtectedBranch(ctx, store, rule.ID)) }()
			before := mainHead()
			row := keep(valid + "# reviewed\n")
			var check api.PipelineUnsavedCheck
			call("POST", rows+"/check", pick(row), http.StatusOK, &check)
			assert.False(t, check.CanSave)
			assert.Contains(t, check.Why, "approval")
			assert.True(t, check.CanAsk)
			require.NotEmpty(t, check.Candidates)

			var refused api.AgentError
			call("POST", rows+"/save", pick(row), http.StatusForbidden, &refused)
			assert.Equal(t, true, refused.Current["can_ask"])
			assert.Equal(t, before, mainHead())

			body := pick(row)
			if c := check.Candidates[0]; c.Team {
				body["teams"] = []int64{c.ID}
			} else {
				body["reviewers"] = []int64{c.ID}
			}
			var asked api.PipelinePromotion
			call("POST", rows+"/ask", body, http.StatusOK, &asked)
			assert.True(t, asked.Waiting)
			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: store.ID, Index: asked.Number})
			assert.True(t, strings.HasPrefix(pr.HeadBranch, "asks/2/"), pr.HeadBranch)
			var list api.PipelineUnsavedList
			call("GET", rows, nil, http.StatusOK, &list)
			assert.Empty(t, list.Unsaved, "the pull request holds them now")
			assert.Equal(t, before, mainHead())

			again := keep(valid + "# reviewed\n") // as if the first ask was cut short before its changes went
			body["rows"] = pick(again)["rows"]
			var retried api.PipelinePromotion
			call("POST", rows+"/ask", body, http.StatusOK, &retried)
			assert.Equal(t, asked.Number, retried.Number, "the open pull request with these changes answers")
			call("GET", rows, nil, http.StatusOK, &list)
			assert.Empty(t, list.Unsaved)

			askHead, err := gitRepo.GetBranchCommitID(ctx, pr.HeadBranch)
			require.NoError(t, err)
			call("POST", rows+"/take-back", map[string]any{"pull": asked.Number, "head": strings.Repeat("0", 40)}, http.StatusConflict, nil)
			assert.False(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: pr.IssueID}).IsClosed, "the page read another head")
			meanwhile := keep(valid + "# meanwhile\n")
			var back api.PipelineTakeBack
			call("POST", rows+"/take-back", map[string]any{"pull": asked.Number, "head": askHead}, http.StatusOK, &back)
			assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: pr.IssueID}).IsClosed)
			assert.NotEmpty(t, back.Problem, "a change to the same file is in the way")
			call("GET", rows, nil, http.StatusOK, &list)
			require.Len(t, list.TakenBack, 1, "offered until it can come in")
			assert.Equal(t, asked.Number, list.TakenBack[0].Pull)
			call("DELETE", fmt.Sprintf("%s/files/pipelines/live.yaml?version=%d", rows, meanwhile.Version), nil, http.StatusNoContent, nil)
			call("POST", rows+"/old-draft", map[string]any{"branch": pr.HeadBranch, "head": askHead}, http.StatusOK, nil)
			list = api.PipelineUnsavedList{} // taken_back is left out when empty
			call("GET", rows, nil, http.StatusOK, &list)
			require.Len(t, list.Unsaved, 1, "the edits are back")
			assert.Empty(t, list.TakenBack)
			assert.Equal(t, before, mainHead())
			call("DELETE", fmt.Sprintf("%s/files/%s?version=%d", rows, list.Unsaved[0].Path, list.Unsaved[0].Version), nil, http.StatusNoContent, nil)
		})

		t.Run("DeleteAndRename", func(t *testing.T) {
			save := func(path string, file map[string]any) {
				head := mainHead()
				from, _ := file["from"].(string)
				blob, err := anorak_service.PipelineFileBlobID(ctx, store, head, cmp.Or(from, path))
				require.NoError(t, err)
				file["blob"] = blob
				var row api.PipelineUnsaved
				call("PUT", rows+"/files/"+path, map[string]any{"version": 0, "base": head, "files": []any{file}}, http.StatusOK, &row)
				resp := owner.MakeRequest(t, NewRequestWithJSON(t, "POST", "/ds/app-ci/pipelines/unsaved/save", pick(row)), NoExpectedStatus) // the page's own route
				require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			}
			gone := func(path string) {
				_, err := anorak_service.ReadPipelineSource(ctx, store, mainHead(), path)
				assert.ErrorIs(t, err, util.ErrNotExist)
			}
			for _, p := range []string{"examples/docker-build.yml", "examples/old.yml"} {
				call("POST", "/api/v1/repos/ds/app-ci/contents/"+p, map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(valid))}, http.StatusCreated, nil)
			}
			save("examples/docker-build.yml", map[string]any{"path": "examples/docker-build.yml", "op": "delete", "content": ""})
			gone("examples/docker-build.yml")
			save("examples/new.yml", map[string]any{"path": "examples/new.yml", "op": "rename", "from": "examples/old.yml", "content": valid})
			gone("examples/old.yml")
			content, err := anorak_service.ReadPipelineSource(ctx, store, mainHead(), "examples/new.yml")
			require.NoError(t, err)
			assert.Equal(t, valid, string(content))
		})

		t.Run("AlreadyLive", func(t *testing.T) {
			changed := keep(valid + "# live already\n")
			var made api.PipelineUnsaved
			call("PUT", rows+"/files/pipelines/made.yaml", map[string]any{"version": 0, "base": mainHead(), "files": []any{
				map[string]any{"path": "pipelines/made.yaml", "op": "create", "content": valid},
			}}, http.StatusOK, &made)
			blob, err := anorak_service.PipelineFileBlobID(ctx, store, mainHead(), "pipelines/live.yaml")
			require.NoError(t, err)
			call("PUT", "/api/v1/repos/ds/app-ci/contents/pipelines/live.yaml", map[string]any{"sha": blob, "content": base64.StdEncoding.EncodeToString([]byte(valid + "# live already\n"))}, http.StatusOK, nil)
			call("POST", "/api/v1/repos/ds/app-ci/contents/pipelines/made.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(valid))}, http.StatusCreated, nil)
			both := map[string]any{"rows": []any{
				map[string]any{"path": changed.Path, "version": changed.Version},
				map[string]any{"path": made.Path, "version": made.Version},
			}}
			call("POST", rows+"/save", both, http.StatusUnprocessableEntity, nil) // as after a save cut short between its push and dropping them
			var list api.PipelineUnsavedList
			call("GET", rows, nil, http.StatusOK, &list)
			assert.Empty(t, list.Unsaved, "changes production has already are dropped")
		})
	})
}
