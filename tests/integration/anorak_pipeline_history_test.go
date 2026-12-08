// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	auth_model "gitea.dev/models/auth"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPipelineHistory lists hp/app's store's versions: its first commit, a file added by hand and three promotes.
func TestAnorakPipelineHistory(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		owner := loginUser(t, "user2")
		ownerToken := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository)
		api := func(method, path string, body any, status int) {
			MakeRequest(t, NewRequestWithJSON(t, method, path, body).AddTokenAuth(ownerToken), status)
		}
		api("POST", "/api/v1/orgs", map[string]any{"username": "hp"}, http.StatusCreated)
		api("POST", "/api/v1/orgs/hp/repos", map[string]any{"name": "app", "auto_init": true, "readme": "Default", "default_branch": "main"}, http.StatusCreated)
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "hp", LowerName: "app"})
		store, _, err := anorak_service.EnsureOwnStore(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), code)
		require.NoError(t, err)
		const valid = "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		api("POST", "/api/v1/repos/hp/app-ci/contents/pipelines/live.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(valid)), "message": "Add live by hand"}, http.StatusCreated)
		gitRepo, err := git.OpenRepository(ctx, store)
		require.NoError(t, err)
		defer gitRepo.Close()
		head := func(branch string) string {
			id, _ := gitRepo.GetBranchCommitID(ctx, branch)
			return id
		}
		post := func(path string, body map[string]any) map[string]any {
			out := map[string]any{}
			require.NoError(t, json.Unmarshal(owner.MakeRequest(t, NewRequestWithJSON(t, "POST", path, body), http.StatusOK).Body.Bytes(), &out))
			return out
		}
		save := func(p string) {
			post("/hp/app-ci/pipelines/draft", map[string]any{"branch": "main", "files": []any{map[string]any{"path": p, "op": "create", "content": valid}}})
		}
		_, n0, err := anorak_service.ListVersions(ctx, store, "", 1)
		require.NoError(t, err)
		for i, note := range []string{"Add one", "Add two", "Add three"} {
			save(fmt.Sprintf("pipelines/p%d.yaml", i+1))
			post("/hp/app-ci/pipelines/promote", map[string]any{"head": head("drafts/2"), "note": note})
		}

		versions, total, err := anorak_service.ListVersions(ctx, store, "", 1)
		require.NoError(t, err)
		require.Equal(t, n0+3, total, "the store's first commits, the push by hand and three promotes")
		var notes []string
		for _, v := range versions {
			notes = append(notes, fmt.Sprintf("v%d %s", v.Number, v.Note))
		}
		v := func(n int, note string) string { return fmt.Sprintf("v%d %s", n, note) }
		assert.Equal(t, []string{v(n0+3, "Add three"), v(n0+2, "Add two"), v(n0+1, "Add one"), v(n0, "Add live by hand")}, notes[:4])
		assert.Equal(t, head("main"), versions[0].Commit)
		assert.Equal(t, []string{"p3"}, versions[0].Pipelines())
		assert.NotZero(t, versions[0].Pull, "a promote's pull request")
		assert.Zero(t, versions[3].Pull, "a push")
		assert.Equal(t, "user2", versions[0].ByName)
		assert.Equal(t, "user2", versions[3].ByName, "the author, by email")

		one, total, err := anorak_service.ListVersions(ctx, store, "pipelines/p1.yaml", 1)
		require.NoError(t, err)
		require.Equal(t, 1, total)
		assert.Equal(t, n0+1, one[0].Number)

		save("pipelines/draft.yaml")
		_, err = anorak_service.VersionAt(ctx, store, head("drafts/2"))
		assert.ErrorIs(t, err, util.ErrNotExist, "a draft's commit is no version")

		t.Run("Page", func(t *testing.T) {
			doc := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/hp/app/pipelines/history"), http.StatusOK).Body)
			assert.Equal(t, "/hp/app/pipelines/history", doc.Find(".pipelines-subnav a.on").AttrOr("href", ""))
			row := func(n int) string { return fmt.Sprintf(`.pb-vr[data-version="%d"]`, n) }
			assert.Equal(t, n0+3, doc.Find(".pb-vr").Length())
			assert.True(t, doc.Find(row(n0+3)).HasClass("now"))
			assert.Contains(t, doc.Find(row(n0+1)+" small").Text(), "p1")
			view := doc.Find(row(n0+1)+" a.pb-btn").AttrOr("href", "")
			assert.Equal(t, "/hp/app/pipelines?ci=hp%2Fapp-ci&ref_type=commit&ref="+one[0].Commit, view)
			assert.Equal(t, "/hp/app-ci/archive/"+one[0].Commit+".zip", doc.Find(row(n0+1)+" a[download]").AttrOr("href", ""))
			assert.Equal(t, "/hp/app-ci/archive/main.zip", doc.Find(".pipelines-subnav a[download]").AttrOr("href", ""))
			assert.Contains(t, doc.Find("#pb-store-clone [data-clipboard-text]").AttrOr("data-clipboard-text", ""), "/hp/app-ci.git")

			doc = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/hp/app/pipelines/history?file=pipelines/p1.yaml"), http.StatusOK).Body)
			assert.Equal(t, 1, doc.Find(".pb-vr").Length())

			assert.Equal(t, "/hp/app/pipelines/history", owner.MakeRequest(t, NewRequest(t, "GET", "/hp/app-ci/pipelines/history"), http.StatusFound).Header().Get("Location"))
			reader := loginUser(t, "user5")
			reader.MakeRequest(t, NewRequest(t, "GET", "/hp/app/pipelines/history"), http.StatusOK)
			owner.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pipelines/history"), http.StatusNotFound) // no store
		})

		t.Run("ViewAndChip", func(t *testing.T) {
			doc := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/hp/app/pipelines?ref_type=commit&ref="+one[0].Commit+"&file=pipelines/p1.yaml"), http.StatusOK).Body)
			line := doc.Find(`[data-testid="version-line"]`)
			assert.Contains(t, line.Text(), fmt.Sprintf("Version %d · Add one", n0+1))
			back := line.Find("a").AttrOr("href", "")
			assert.Contains(t, back, "ref_type=branch")
			assert.Contains(t, back, "ref=main")

			doc = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/hp/app/pipelines?ref_type=branch&ref=main&file=pipelines/p1.yaml"), http.StatusOK).Body)
			chip := doc.Find(`[data-testid="file-version"]`)
			assert.Contains(t, chip.Text(), fmt.Sprintf("version %d", n0+1))
			assert.Equal(t, "/hp/app/pipelines/history?file=pipelines%2Fp1.yaml", chip.AttrOr("href", ""))
			raw, _ := doc.Find("#pipeline-graph").Attr("data-editor")
			var editor struct {
				Draft struct {
					Version     int    `json:"version"`
					HistoryLink string `json:"history_link"`
					PromotedBy  string `json:"promoted_by"`
				} `json:"draft"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &editor))
			assert.Equal(t, n0+3, editor.Draft.Version)
			assert.Equal(t, "/hp/app/pipelines/history", editor.Draft.HistoryLink)
		})

		t.Run("CloneAndExport", func(t *testing.T) {
			dir := t.TempDir()
			cloneURL, _ := url.Parse(u.String() + "hp/app-ci.git")
			cloneURL.User = url.UserPassword("user2", userPassword)
			require.NoError(t, git.Clone(ctx, cloneURL.String(), filepath.Join(dir, "store"), git.CloneRepoOptions{}))
			assert.FileExists(t, filepath.Join(dir, "store", "pipelines", "p3.yaml"))

			resp := owner.MakeRequest(t, NewRequest(t, "GET", "/hp/app-ci/archive/main.zip"), http.StatusOK)
			body := resp.Body.Bytes()
			zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
			require.NoError(t, err)
			var names []string
			for _, f := range zr.File {
				names = append(names, f.Name)
			}
			assert.Contains(t, strings.Join(names, " "), "pipelines/p3.yaml")
		})
	})
}
