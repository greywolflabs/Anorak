// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"gitea.dev/models/anorak/putlive"
	auth_model "gitea.dev/models/auth"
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

// TestAnorakPipelineRestore restores versions of rs/app-ci, rs/app's pipeline repository: user2 owns rs, user4 and
// user5 change both through a team and may promote while writers promote.
func TestAnorakPipelineRestore(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		owner := loginUser(t, "user2")
		ownerToken := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository)
		apiAs := func(token, method, path string, body any, status int) {
			req := NewRequestWithJSON(t, method, path, body).AddTokenAuth(token)
			if body == nil {
				req = NewRequest(t, method, path).AddTokenAuth(token)
			}
			MakeRequest(t, req, status)
		}
		apiAs(ownerToken, "POST", "/api/v1/orgs", map[string]any{"username": "rs"}, http.StatusCreated)
		apiAs(ownerToken, "POST", "/api/v1/orgs/rs/repos", map[string]any{"name": "app", "auto_init": true, "readme": "Default", "default_branch": "main"}, http.StatusCreated)
		var team api.Team
		req := NewRequestWithJSON(t, "POST", "/api/v1/orgs/rs/teams", map[string]any{"name": "writers", "permission": "write", "units": []string{"repo.code", "repo.pulls"}}).AddTokenAuth(ownerToken)
		require.NoError(t, json.Unmarshal(MakeRequest(t, req, http.StatusCreated).Body.Bytes(), &team))
		for _, name := range []string{"user4", "user5"} {
			apiAs(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/members/%s", team.ID, name), nil, http.StatusNoContent)
		}
		apiAs(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/repos/rs/app", team.ID), nil, http.StatusNoContent)
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "rs", LowerName: "app"})
		store := linkedPipelineRepo(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), code)
		adminsPutLive(t, store, false)
		apiAs(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/repos/rs/app-ci", team.ID), nil, http.StatusNoContent)
		user4, user5 := loginUser(t, "user4"), loginUser(t, "user5")
		token5 := getTokenForLoggedInUser(t, user5, auth_model.AccessTokenScopeWriteRepository)
		gitRepo, err := git.OpenRepository(ctx, store)
		require.NoError(t, err)
		defer gitRepo.Close()
		head := func(branch string) string {
			id, _ := gitRepo.GetBranchCommitID(ctx, branch)
			return id
		}
		blob := func(at, p string) string {
			b, err := anorak_service.PipelineFileBlobID(ctx, store, at, p)
			if err != nil {
				return ""
			}
			return b
		}
		pipelineFile := func(status, step string) string {
			s := "on: workflow_dispatch\nanorak:\n  runs-here: true\n" // its own rows, whose status names must differ
			if status != "" {
				s += "  status: " + status + "\n"
			}
			return s + "jobs:\n  build:\n    runs-on: x\n    steps:\n      - run: " + step + "\n"
		}
		post := func(s *TestSession, path string, body map[string]any, status int) map[string]any {
			out := map[string]any{}
			require.NoError(t, json.Unmarshal(s.MakeRequest(t, NewRequestWithJSON(t, "POST", path, body), status).Body.Bytes(), &out))
			return out
		}
		promote := func(note string, files ...map[string]any) string {
			post(owner, "/rs/app-ci/pipelines/draft", map[string]any{"branch": "main", "files": files}, http.StatusOK)
			post(owner, "/rs/app-ci/pipelines/promote", map[string]any{"head": head("drafts/2"), "note": note}, http.StatusOK)
			return head("main")
		}
		create := func(p, content string) map[string]any {
			return map[string]any{"path": p, "op": "create", "content": content}
		}
		update := func(p, content string) map[string]any {
			return map[string]any{"path": p, "op": "update", "content": content, "blob": blob(head("main"), p)}
		}
		versionOf := func(sha string) int {
			v, err := anorak_service.VersionAt(ctx, store, sha)
			require.NoError(t, err)
			return v.Number
		}
		restore := func(s *TestSession, body map[string]any, status int) map[string]any {
			return post(s, "/rs/app-ci/pipelines/restore", body, status)
		}
		restoreNow := func(s *TestSession, version, file string) map[string]any {
			check := restore(s, map[string]any{"check": true, "version": version, "file": file}, http.StatusOK)
			return restore(s, map[string]any{"version": version, "file": file, "production": check["head"], "note": check["title"]}, http.StatusOK)
		}
		content := func(at, p string) string {
			b, err := anorak_service.ReadPipelineSource(ctx, store, at, p)
			if err != nil {
				return ""
			}
			return string(b)
		}
		newestNote := func() string {
			versions, _, err := anorak_service.ListVersions(ctx, store, "", 1)
			require.NoError(t, err)
			return versions[0].Note
		}

		vA := promote("A", create("pipelines/a.yaml", pipelineFile("", "a1")), create("pipelines/b.yaml", pipelineFile("", "b1")))
		promote("B", update("pipelines/a.yaml", pipelineFile("x", "a2")), update("pipelines/b.yaml", pipelineFile("", "b2")))
		vC := promote("C", create("pipelines/c.yaml", pipelineFile("a", "c1")))
		post(user5, "/rs/app-ci/pipelines/draft", map[string]any{"branch": "main", "files": []any{create("pipelines/d.yaml", pipelineFile("", "d1"))}}, http.StatusOK)
		draft5 := head("drafts/5")

		t.Run("Check", func(t *testing.T) {
			check := restore(owner, map[string]any{"check": true, "version": vA}, http.StatusOK)
			assert.Equal(t, fmt.Sprintf("Restore version %d", versionOf(vA)), check["title"])
			assert.Equal(t, vC, check["head"], "pins production")
			assert.Len(t, check["files"], 3, "a and b back, c removed")
			restore(owner, map[string]any{"check": true, "version": draft5}, http.StatusNotFound) // no version
			restore(owner, map[string]any{"check": true, "version": vC}, http.StatusForbidden)    // production is that version
			alone := restore(owner, map[string]any{"check": true, "version": vA, "file": "pipelines/a.yaml"}, http.StatusUnprocessableEntity)
			assert.Equal(t, true, alone["restore_all"], "a's status is c's now: restoring everything may pass")
		})

		t.Run("OnePipeline", func(t *testing.T) {
			restoreNow(owner, vA, "pipelines/b.yaml")
			assert.Equal(t, pipelineFile("", "b1"), content(head("main"), "pipelines/b.yaml"))
			assert.Equal(t, pipelineFile("x", "a2"), content(head("main"), "pipelines/a.yaml"), "the others stay at their newest")
			assert.NotEmpty(t, content(head("main"), "pipelines/c.yaml"))
			assert.Equal(t, fmt.Sprintf("Restore version %d", versionOf(vA)), newestNote())
			assert.Empty(t, head("restores/2"), "its branch is gone")
		})

		t.Run("Everything", func(t *testing.T) {
			restoreNow(owner, vA, "")
			treeOf := func(sha string) string {
				c, err := gitRepo.GetCommit(ctx, sha)
				require.NoError(t, err)
				return c.Tree().ID.String()
			}
			assert.Equal(t, treeOf(vA), treeOf(head("main")), "production is version A again")
			assert.Equal(t, fmt.Sprintf("Restore version %d", versionOf(vA)), newestNote())
			assert.Equal(t, draft5, head("drafts/5"), "drafts are left alone")
			d, err := anorak_service.ReadDraft(ctx, store, putlive.DraftBranch(5))
			require.NoError(t, err)
			assert.True(t, d.ProductionMoved())
		})

		t.Run("ProductionMoved", func(t *testing.T) {
			check := restore(owner, map[string]any{"check": true, "version": vC}, http.StatusOK)
			promote("E", create("pipelines/e.yaml", pipelineFile("", "e1")))
			out := restore(owner, map[string]any{"version": vC, "production": check["head"], "note": check["title"]}, http.StatusConflict)
			assert.Equal(t, true, out["stale"])
			assert.Empty(t, head("restores/2"))
		})

		t.Run("Review", func(t *testing.T) {
			owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/rs/app-ci/settings/pipelines/promote", map[string]string{"admins_put_live": "false", "review_approvals": "1"}), http.StatusOK)
			check := restore(user4, map[string]any{"check": true, "version": vC}, http.StatusOK)
			require.NotNil(t, check["review"], "asks for a review first")
			out := restore(user4, map[string]any{"version": vC, "production": check["head"], "note": check["title"], "reviewers": []int64{5}}, http.StatusOK)
			assert.Equal(t, true, out["waiting"])
			assert.Equal(t, true, restore(user4, map[string]any{"check": true, "version": vA}, http.StatusConflict)["waiting"], "one restore at a time")
			pr, has, err := anorak_service.RestorePull(ctx, store, 4)
			require.NoError(t, err)
			require.True(t, has)
			apiAs(token5, "POST", fmt.Sprintf("/api/v1/repos/rs/app-ci/pulls/%d/reviews", pr.Index), map[string]any{"event": "APPROVED", "body": "ok"}, http.StatusOK)
			assert.Eventually(t, func() bool {
				return unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID}).HasMerged
			}, 10*time.Second, 100*time.Millisecond, "goes live by itself once approved")
			versions, _, err := anorak_service.ListVersions(ctx, store, "", 1)
			require.NoError(t, err)
			assert.Equal(t, []string{"user5"}, versions[0].ReviewedBy)
			assert.Eventually(t, func() bool { return head("restores/4") == "" }, 10*time.Second, 100*time.Millisecond, "the merged branch is removed")
		})

		t.Run("AskToRestore", func(t *testing.T) {
			owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/rs/app-ci/settings/pipelines/promote", map[string]string{"review_approvals": "0", "admins_put_live": "true"}), http.StatusOK)
			before := head("main")
			check := restore(user4, map[string]any{"check": true, "version": vA}, http.StatusOK)
			assert.Equal(t, true, check["ask"])
			out := restore(user4, map[string]any{"version": vA, "production": check["head"], "note": check["title"], "reviewers": []int64{2}}, http.StatusOK)
			assert.Equal(t, true, out["waiting"])
			assert.Equal(t, before, head("main"), "an ask never goes live by itself")
			doc := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/rs/app/pipelines"), http.StatusOK).Body)
			assert.Contains(t, doc.Find(`[data-testid="pipeline-ask"]`).Text(), "user4 asks: Restore version")
			doc = NewHTMLParser(t, user4.MakeRequest(t, NewRequest(t, "GET", "/rs/app/pipelines/history"), http.StatusOK).Body)
			assert.Equal(t, 1, doc.Find(`[data-testid="restore-waiting"]`).Length())
			assert.Contains(t, doc.Find("[data-restore-version]").First().Text(), "Ask to restore")
			post(user4, "/rs/app-ci/pipelines/restore/take-back", map[string]any{}, http.StatusOK)
			_, has, err := anorak_service.RestorePull(ctx, store, 4)
			require.NoError(t, err)
			assert.False(t, has)
		})
	})
}
