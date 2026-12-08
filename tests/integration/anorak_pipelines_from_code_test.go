// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPipelinesFromCodeRepo checks a code repo's builder page on the CI repos it links: the picker, links that stay
// on the code repo, edits that go to the CI repo only for its writers, and the Triggers page's old URLs.
func TestAnorakPipelinesFromCodeRepo(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		const file = "pipelines/deploy.yaml"
		code, ci, _ := newAnorakRepos(t, user2, "fromcode", map[string]string{file: "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps: [{run: make}]\n"})
		other, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "fromcode-a-ci", AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
		require.NoError(t, err)
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, other))
		secret, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "fromcode-secret-ci", AutoInit: true, Readme: "Default", DefaultBranch: "main", IsPrivate: true}, true)
		require.NoError(t, err)
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, secret))
		testCreateFileInBranch(t, user2, secret, createFileInBranchOptions{OldBranch: "main"}, map[string]string{file: "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps: [{run: make}]\n"})
		for _, r := range []int64{ci.ID, other.ID, secret.ID} {
			_, err = anorak_model.AddCILink(ctx, code.ID, r, user2.ID)
			require.NoError(t, err)
		}
		_, err = db.GetEngine(ctx).Where("repo_id = ?", ci.ID).Cols("created_for_repo_id").Update(&anorak_model.PipelineRepo{CreatedFor: code.ID})
		require.NoError(t, err)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, code, user4, perm_model.AccessModeRead)) // so reads the code repo's store, its CI repo

		writer, codeWriter := loginUser(t, user2.Name), loginUser(t, user4.Name)
		base := "/" + code.FullName() + "/pipelines"
		ciQuery := "ci=" + url.QueryEscape(ci.FullName())

		doc := NewHTMLParser(t, writer.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body)
		assert.Zero(t, doc.Find(".pb-cipick").Length(), "no Pipelines in picker: the list shows the repo's own store")
		assert.Equal(t, "Pipelines", strings.TrimSpace(doc.Find(".pb-files .pb-sh").First().Find("span").First().Text()))
		assert.Equal(t, base+"?"+ciQuery+"&ref_type=branch&ref=main&file="+url.QueryEscape(file), doc.Find(".pb-f[data-path]").AttrOr("href", ""))
		assert.Equal(t, "/"+ci.FullName()+"/archive/main.zip", doc.Find("[data-store-foot] a[download]").AttrOr("href", ""), "its own store: Stored in git · Clone · Export")
		graph := doc.Find("#pipeline-graph")
		assert.Contains(t, graph.AttrOr("data-editor", ""), `"edit_link":"/`+ci.FullName()+`/pipelines/edit"`, "edits go to the pipeline repo, whose route checks the writer")
		assert.Contains(t, graph.AttrOr("data-editor", ""), `"files_link":"`+base+"?"+ciQuery)
		assert.Equal(t, base+"/"+file+"/{node}?"+ciQuery+"&ref_type=branch&ref=main", graph.AttrOr("data-node-link", ""))

		assert.Equal(t, "/"+other.FullName()+"/pipelines", writer.MakeRequest(t, NewRequest(t, "GET", base+"?ci="+url.QueryEscape(other.FullName())), http.StatusFound).Header().Get("Location"),
			"another linked pipeline repo opens on its own tab")
		assert.Equal(t, "/"+other.FullName()+"/pipelines/"+file+"/build?ref=main", writer.MakeRequest(t, NewRequest(t, "GET", base+"/"+file+"/build?ci="+url.QueryEscape(other.FullName())+"&ref=main"), http.StatusFound).Header().Get("Location"))
		assert.Equal(t, base+"?workflow=ci.yml", writer.MakeRequest(t, NewRequest(t, "GET", base+"?ci="+url.QueryEscape(other.FullName())+"&workflow=ci.yml"), http.StatusFound).Header().Get("Location"), "the repo's own workflow stays here")
		writer.MakeRequest(t, NewRequest(t, "GET", base+"/a%2F..%2Fb.yaml/build?ci="+url.QueryEscape(other.FullName())), http.StatusNotFound)
		writer.MakeRequest(t, NewRequest(t, "GET", base+"?ci=user2/repo1"), http.StatusNotFound) // not linked
		writer.MakeRequest(t, NewRequest(t, "GET", base+"?ci=nobody/nothing"), http.StatusNotFound)

		node := NewHTMLParser(t, writer.MakeRequest(t, NewRequest(t, "GET", base+"/"+file+"/build?"+ciQuery), http.StatusOK).Body)
		assert.Equal(t, base+"?"+ciQuery+"&ref_type=branch&ref=main&file="+url.QueryEscape(file), node.Find(".pb-back").AttrOr("href", ""))
		ref := writer.MakeRequest(t, NewRequest(t, "GET", base+"/ref/branch/main?"+ciQuery), http.StatusFound)
		assert.Equal(t, base+"?"+ciQuery+"&ref_type=branch&ref=main", ref.Header().Get("Location"))
		for old, want := range map[string]string{"/runs/1?trigger=1": "/triggers/runs/1?trigger=1", "/1/edit": "/triggers/1/edit", "/new": "/pipelines/shared/new", "/whatever": "/pipelines"} {
			assert.Equal(t, "/"+code.FullName()+want, writer.MakeRequest(t, NewRequest(t, "GET", base+old), http.StatusFound).Header().Get("Location"), "the Triggers page's old URLs keep working")
		}

		// a reader of the CI repo proposes through a fork (#641)
		doc = NewHTMLParser(t, codeWriter.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body)
		assert.Contains(t, doc.Find("#pipeline-graph").AttrOr("data-editor", ""), `"fork":"user4/`+ci.Name+`"`)
		edit := map[string]any{"branch": "main", "file": file, "content": "on: workflow_call\n", "file_ops": []any{}}
		codeWriter.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ci.FullName()+"/pipelines/edit", edit), http.StatusOK)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ci.FullName()+"/pipelines/edit", edit), http.StatusOK)

		// a linked CI repo the viewer can't read is neither offered nor served, by name or through its pages
		secretQuery := "?ci=" + url.QueryEscape(secret.FullName())
		for name, sess := range map[string]*TestSession{"code writer": codeWriter, "visitor": emptyTestSession(t)} {
			body := sess.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body.String()
			assert.NotContains(t, body, secret.Name, name)
			assert.Contains(t, body, ci.FullName(), name)
			for _, page := range []string{base + secretQuery, base + "/" + file + "/build" + secretQuery, base + "/nodes/x.yaml" + secretQuery} {
				sess.MakeRequest(t, NewRequest(t, "GET", page), http.StatusNotFound)
			}
		}

		// a Run as post returns to the code repo's page only for someone who can read the code repo
		hidden, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "fromcode-hidden", IsPrivate: true}, true)
		require.NoError(t, err)
		_, err = anorak_model.AddCILink(ctx, hidden.ID, ci.ID, user2.ID)
		require.NoError(t, err)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, code, user4, perm_model.AccessModeAdmin)) // the store's access follows, and removing another's OK there takes promoting
		runAs := func(sess *TestSession, from int64) string {
			link := fmt.Sprintf("/%s/pipelines/node/run-as?ref_type=branch&ref=main&file=%s&node=build&remove=%d&from=%d", ci.FullName(), url.QueryEscape(file), user2.ID, from)
			return sess.MakeRequest(t, NewRequest(t, "POST", link), http.StatusSeeOther).Header().Get("Location")
		}
		assert.Equal(t, base+"/"+file+"/build?"+ciQuery+"&ref=main&ref_type=branch", runAs(writer, code.ID))
		assert.Equal(t, "/"+ci.FullName()+"/pipelines/"+file+"/build?ref=main&ref_type=branch", runAs(codeWriter, hidden.ID), "no private code repo's name in the redirect")

		// no pipelines yet: the first-pipeline page, whose New pipeline makes the store on confirm
		lone := "/user2/repo1/pipelines"
		owner := loginUser(t, "user2")
		doc = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", lone), http.StatusOK).Body)
		assert.Contains(t, doc.Find("[data-pipelines-welcome]").Text(), "Build this repo's first pipeline")
		assert.Equal(t, 2, doc.Find("[data-pb-new-file]").Length(), "on the page and under None yet")
		assert.Contains(t, doc.Find("#pb-files-app").AttrOr("data-files", ""), `"new_store":true`)
		doc = NewHTMLParser(t, MakeRequest(t, NewRequest(t, "GET", lone), http.StatusOK).Body)
		assert.Contains(t, doc.Find("[data-pipelines-welcome]").Text(), "No pipelines yet")
		assert.Zero(t, doc.Find("[data-pb-new-file], #pb-files-app").Length())

		newFile := func(sess *TestSession, path string, status int) map[string]any {
			resp := sess.MakeRequest(t, NewRequestWithJSON(t, "POST", lone+"/store/files", map[string]any{"branch": "master", "op": "create", "path": path}), status)
			return DecodeJSON(t, resp, map[string]any{})
		}
		newFile(owner, "nodes/build.yaml", http.StatusBadRequest)
		store, err := anorak_model.OwnStoreOf(ctx, 1)
		require.NoError(t, err)
		assert.Nil(t, store, "a name that can't be a pipeline makes no store")
		loginUser(t, "user5").MakeRequest(t, NewRequestWithJSON(t, "POST", lone+"/store/files", map[string]any{"op": "create", "path": "build.yaml"}), http.StatusNotFound)
		made := newFile(owner, "build.yaml", http.StatusOK)
		assert.Equal(t, "user2/repo1-ci", made["repo"])
		assert.Equal(t, "master", made["branch"])
		assert.Contains(t, made["entries"], "build.yaml")
		assert.Equal(t, "/user2/repo1/pipelines?ref=master&ref_type=branch&file=", made["file_link"])
		store, err = anorak_model.OwnStoreOf(ctx, 1)
		require.NoError(t, err)
		require.NotNil(t, store)
		assert.Equal(t, "repo1-ci", store.Name)

		doc = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", lone), http.StatusOK).Body)
		assert.Equal(t, 1, doc.Find("[data-pipelines-welcome]").Length(), "the store has no pipeline yet")
		foot := doc.Find("[data-store-foot]")
		assert.Contains(t, foot.Text(), "Stored in git")
		assert.Equal(t, "/user2/repo1-ci/archive/master.zip", foot.Find("a[download]").AttrOr("href", ""))
		assert.Contains(t, foot.Find("[data-clipboard-text]").AttrOr("data-clipboard-text", ""), "/user2/repo1-ci.git")
	})
}
