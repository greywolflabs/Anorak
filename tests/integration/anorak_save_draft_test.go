// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakSaveDraft saves drafts in dp/app's own pipeline store: user4 and user5 change dp/app's code through a team,
// user2 owns dp and may add its triggers.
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
		store, _, err := anorak_service.EnsureOwnStore(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), code)
		require.NoError(t, err)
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
			if on, ok := doc.Find(".pb-draft-seg a.on").Attr("href"); ok { // with a draft the switch stands in for the branch
				q, err := url.Parse(on)
				require.NoError(t, err)
				return q.Query().Get("ref")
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
			doc := NewHTMLParser(t, user4.MakeRequest(t, NewRequest(t, "GET", "/dp/app/pipelines?file=pipelines/live.yaml"), http.StatusOK).Body)
			raw, _ := doc.Find("#pipeline-graph").Attr("data-graph")
			var graph struct {
				Marks anorak_service.DraftMarks `json:"marks"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &graph))
			assert.Equal(t, map[string]string{"build": "changed", "review": "new"}, graph.Marks.Nodes)
			tag := func(doc *HTMLDoc, p string) string {
				return strings.TrimSpace(doc.Find(fmt.Sprintf(`.pb-f[data-path="%s"] [data-pb-draft-tag], .pb-f[data-draft-row][data-filter="%s"] [data-pb-draft-tag]`, p, p)).Text())
			}
			assert.Equal(t, "draft", tag(doc, "pipelines/live.yaml"))
			assert.Equal(t, "new draft", tag(doc, "pipelines/build.yaml"))
			prod := NewHTMLParser(t, user4.MakeRequest(t, NewRequest(t, "GET", "/dp/app/pipelines?ref_type=branch&ref=main&file=pipelines/live.yaml"), http.StatusOK).Body)
			assert.Equal(t, "draft", tag(prod, "pipelines/live.yaml"))
			assert.Equal(t, "new draft", tag(prod, "pipelines/build.yaml"), "listed on production too")
			theirs := NewHTMLParser(t, user5.MakeRequest(t, NewRequest(t, "GET", "/dp/app/pipelines?file=pipelines/live.yaml"), http.StatusOK).Body)
			assert.Equal(t, 0, theirs.Find("[data-pb-draft-tag]").Length(), "nobody else sees them")
		})

		t.Run("UpdateDraft", func(t *testing.T) {
			update := func(choices map[string]string, status int) map[string]any {
				resp := user4.MakeRequest(t, NewRequestWithJSON(t, "POST", "/dp/app-ci/pipelines/draft/update", map[string]any{"head": head("drafts/4"), "choices": choices}), status)
				out := map[string]any{}
				require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
				return out
			}
			moved := func() bool {
				doc := NewHTMLParser(t, user4.MakeRequest(t, NewRequest(t, "GET", "/dp/app/pipelines?file=pipelines/live.yaml"), http.StatusOK).Body)
				raw, _ := doc.Find("#pipeline-graph").Attr("data-editor")
				var editor struct {
					Draft struct {
						ProductionMoved bool `json:"production_moved"`
					} `json:"draft"`
				}
				require.NoError(t, json.Unmarshal([]byte(raw), &editor))
				return editor.Draft.ProductionMoved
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
			assert.Equal(t, "drafts/4", shownRef(user4, ""), "pages open on the draft")
			assert.Equal(t, "main", shownRef(user5, ""))
			doc := NewHTMLParser(t, user5.MakeRequest(t, NewRequest(t, "GET", "/dp/app/pipelines?ref_type=branch&ref=drafts/4"), http.StatusOK).Body)
			assert.Equal(t, 1, doc.Find(`[data-testid="draft-read-only"]`).Length(), "someone else's draft is read-only")
			theirs := head("drafts/4")
			save(user5, "main", http.StatusOK, map[string]any{"path": "pipelines/lint.yaml", "op": "create", "content": valid})
			assert.Equal(t, theirs, head("drafts/4"))
			assert.Equal(t, "drafts/5", shownRef(user5, ""))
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
			raw, _ := doc.Find("#pipeline-graph").Attr("data-editor")
			var editor struct {
				Draft struct {
					PromotedByYou bool `json:"promoted_by_you"`
				} `json:"draft"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &editor))
			return editor.Draft.PromotedByYou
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
			require.NoError(t, anorak_model.SetWritersPromote(ctx, code.OwnerID, code.ID, true))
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
			require.NoError(t, anorak_model.SetWritersPromote(ctx, code.OwnerID, code.ID, false))
			save(user5, "main", http.StatusOK, map[string]any{"path": "pipelines/lint.yaml", "op": "create", "content": valid})
			promote(user5, map[string]any{"head": head("drafts/5"), "note": "Lint", "reviewers": []int64{2}}, http.StatusOK)
			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: store.ID, HeadBranch: "drafts/5", BaseBranch: "main"}, unittest.Cond("has_merged = ?", false))
			testPullMerge(t, owner, "dp", "app-ci", strconv.FormatInt(pr.Index, 10), MergeOptions{Style: repo_model.MergeStyleSquash, HeadCommitID: head("drafts/5")})
			assert.Empty(t, head("drafts/5"), "merging the draft's pull request in the store is the same as Promote")
		})
	})
}
