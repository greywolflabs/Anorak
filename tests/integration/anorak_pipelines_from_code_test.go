// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/test"
	repo_service "gitea.dev/services/repository"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPipelinesFromCodeRepo checks a code repo's builder page on the CI repos it links: a group per linked repo,
// links that stay on the code repo, edits that go to the CI repo only for its writers, and the Triggers page's old URLs.
func TestAnorakPipelinesFromCodeRepo(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		const file = "pipelines/deploy.yaml"
		code, ci, _ := newAnorakRepos(t, user2, "fromcode", map[string]string{file: "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps: [{run: make}]\n"})
		other, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "fromcode-other-ci", AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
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
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, code, user4, perm_model.AccessModeRead))

		writer, codeWriter := loginUser(t, user2.Name), loginUser(t, user4.Name)
		base := "/" + code.FullName() + "/pipelines"
		ciQuery := "ci=" + url.QueryEscape(ci.FullName())

		doc := NewHTMLParser(t, writer.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body)
		groups := doc.Find(".pb-files .pb-sh[data-pb-group]").Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("data-pb-group", "") })
		assert.Equal(t, []string{ci.FullName(), other.FullName(), secret.FullName()}, groups, "by name")
		assert.Equal(t, "From "+ci.FullName(), strings.TrimSpace(doc.Find(".pb-files .pb-sh").First().Find("span").First().Text()))
		assert.Equal(t, base+"?"+ciQuery+"&ref_type=branch&ref=main&file="+url.QueryEscape(file), doc.Find(".pb-f[data-path]").First().AttrOr("href", ""))
		assert.Equal(t, base+"?ci="+url.QueryEscape(secret.FullName())+"&file="+url.QueryEscape(file), doc.Find(".pb-f[data-path]").Last().AttrOr("href", ""), "another group's file opens here on its repo")
		assert.Equal(t, 3, doc.Find("[data-linked-foot] a.tw-font-mono").Length(), "Linked: names each")
		assert.Contains(t, doc.Find("[data-testid=kept-in]").Text(), "Kept in "+ci.FullName())
		assert.Equal(t, 3, doc.Find("[data-pb-new-menu] .item").Length(), "+ New pipeline asks in which")
		graph := doc.Find("#pipeline-graph")
		assert.Contains(t, graph.AttrOr("data-editor", ""), `"edit_link":"/`+ci.FullName()+`/pipelines/edit"`, "edits go to the pipeline repo, whose route checks the writer")
		assert.Contains(t, graph.AttrOr("data-editor", ""), `"files_link":"`+base+"?"+ciQuery)
		assert.Equal(t, base+"/"+file+"/{node}?"+ciQuery+"&ref_type=branch&ref=main", graph.AttrOr("data-node-link", ""))

		newLinks := doc.Find("a.pb-addl").Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("href", "") })
		assert.Contains(t, newLinks, base+"?ci="+url.QueryEscape(other.FullName())+"&new=1", "another group's + New pipeline opens the dialog on its repo")
		history := NewHTMLParser(t, writer.MakeRequest(t, NewRequest(t, "GET", base+"/history?"+ciQuery), http.StatusOK).Body)
		assert.Equal(t, ci.FullName(), history.Find("[data-history-repos] b").Text())
		assert.Equal(t, base+"/history?ci="+url.QueryEscape(secret.FullName()), history.Find("[data-history-repos] a").Last().AttrOr("href", ""))

		// a linked repo's Starts on page on the code tab is the code repo's own row, not the pipeline repo's Starts in card
		onCode := writer.MakeRequest(t, NewRequest(t, "GET", base+"/"+file+"/~on?ci="+url.QueryEscape(secret.FullName())), http.StatusOK)
		editor := NewHTMLParser(t, onCode.Body).Find("#pb-starts-on").AttrOr("data-editor", "")
		assert.Contains(t, editor, `"can":true`)
		assert.NotContains(t, editor, `"starts_in":[`)
		onOwn := writer.MakeRequest(t, NewRequest(t, "GET", "/"+secret.FullName()+"/pipelines/"+file+"/~on"), http.StatusOK)
		assert.Contains(t, NewHTMLParser(t, onOwn.Body).Find("#pb-starts-on").AttrOr("data-editor", ""), `"starts_in":[`)

		doc = NewHTMLParser(t, writer.MakeRequest(t, NewRequest(t, "GET", base+"?ci="+url.QueryEscape(secret.FullName())), http.StatusOK).Body)
		assert.Contains(t, doc.Find("[data-testid=kept-in]").Text(), "Kept in "+secret.FullName(), "another linked pipeline repo opens here")
		assert.Contains(t, doc.Find("#pipeline-graph").AttrOr("data-editor", ""), `"edit_link":"/`+secret.FullName()+`/pipelines/edit"`)
		node := NewHTMLParser(t, writer.MakeRequest(t, NewRequest(t, "GET", base+"/"+file+"/build?ci="+url.QueryEscape(secret.FullName())+"&ref=main"), http.StatusOK).Body)
		assert.Equal(t, base+"?ci="+url.QueryEscape(secret.FullName())+"&ref_type=branch&ref=main&file="+url.QueryEscape(file), node.Find(".pb-back").AttrOr("href", ""))
		writer.MakeRequest(t, NewRequest(t, "GET", base+"?ci=user2/repo1"), http.StatusNotFound) // not linked
		writer.MakeRequest(t, NewRequest(t, "GET", base+"?ci=nobody/nothing"), http.StatusNotFound)

		node = NewHTMLParser(t, writer.MakeRequest(t, NewRequest(t, "GET", base+"/"+file+"/build?"+ciQuery), http.StatusOK).Body)
		assert.Equal(t, base+"?"+ciQuery+"&ref_type=branch&ref=main&file="+url.QueryEscape(file), node.Find(".pb-back").AttrOr("href", ""))
		ref := writer.MakeRequest(t, NewRequest(t, "GET", base+"/ref/branch/main?"+ciQuery), http.StatusFound)
		assert.Equal(t, base+"?"+ciQuery+"&ref_type=branch&ref=main", ref.Header().Get("Location"))
		for old, want := range map[string]string{"/runs/1?trigger=1": "/triggers/runs/1?trigger=1", "/1/edit": "/triggers/1/edit", "/new": "/pipelines/shared/new", "/whatever": "/pipelines"} {
			assert.Equal(t, "/"+code.FullName()+want, writer.MakeRequest(t, NewRequest(t, "GET", base+old), http.StatusFound).Header().Get("Location"), "the Triggers page's old URLs keep working")
		}

		// a reader of the CI repo proposes through a fork (#641)
		doc = NewHTMLParser(t, codeWriter.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body)
		assert.Contains(t, doc.Find("#pipeline-graph").AttrOr("data-editor", ""), `"fork":"user4/`+ci.Name+`"`)
		assert.Contains(t, doc.Find("a.pb-addl").Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("href", "") }),
			base+"?ci="+url.QueryEscape(other.FullName())+"&new=1", "and starts a new pipeline in another group the same way")
		edit := map[string]any{"branch": "main", "file": file, "content": "on: workflow_call\n", "file_ops": []any{}}
		codeWriter.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ci.FullName()+"/pipelines/edit", edit), http.StatusOK)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ci.FullName()+"/pipelines/edit", edit), http.StatusOK)

		// a linked CI repo the viewer can't read is neither offered nor served, by name or through its pages: only counted
		secretQuery := "?ci=" + url.QueryEscape(secret.FullName())
		for name, sess := range map[string]*TestSession{"code writer": codeWriter, "visitor": emptyTestSession(t)} {
			body := sess.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body.String()
			assert.NotContains(t, body, secret.Name, name)
			if name == "visitor" {
				assert.Contains(t, NewHTMLParser(t, strings.NewReader(body)).Find("[data-testid=read-only]").Text(), "takes write access to "+ci.FullName(), "who can't write or fork reads why")
			}
			assert.Contains(t, body, ci.FullName(), name)
			assert.Contains(t, NewHTMLParser(t, strings.NewReader(body)).Find("[data-linked-foot]").Text(), "1 you can't read", name)
			for _, page := range []string{base + secretQuery, base + "/" + file + "/build" + secretQuery, base + "/nodes/x.yaml" + secretQuery} {
				sess.MakeRequest(t, NewRequest(t, "GET", page), http.StatusNotFound)
			}
		}

		// a Run as post returns to the code repo's page only for someone who can read the code repo
		hidden, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "fromcode-hidden", IsPrivate: true}, true)
		require.NoError(t, err)
		_, err = anorak_model.AddCILink(ctx, hidden.ID, ci.ID, user2.ID)
		require.NoError(t, err)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ci, user4, perm_model.AccessModeAdmin)) // removing another's OK takes putting changes live
		runAs := func(sess *TestSession, from int64) string {
			link := fmt.Sprintf("/%s/pipelines/node/run-as?ref_type=branch&ref=main&file=%s&node=build&remove=%d&from=%d", ci.FullName(), url.QueryEscape(file), user2.ID, from)
			return sess.MakeRequest(t, NewRequest(t, "POST", link), http.StatusSeeOther).Header().Get("Location")
		}
		assert.Equal(t, base+"/"+file+"/build?"+ciQuery+"&ref=main&ref_type=branch", runAs(writer, code.ID))
		assert.Equal(t, "/"+ci.FullName()+"/pipelines/"+file+"/build?ref=main&ref_type=branch", runAs(codeWriter, hidden.ID), "no private code repo's name in the redirect")

		// links none: where Anorak pipelines live, and for its admins Make one, Link one you have, Use a single shared pipeline
		lone := "/user2/repo1/pipelines"
		owner := loginUser(t, "user2")
		doc = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", lone+"?link="+url.QueryEscape(other.FullName())), http.StatusOK).Body)
		assert.Contains(t, doc.Find("[data-pipelines-empty]").Text(), "Anorak pipelines live in a pipeline repository")
		make1 := doc.Find("[data-pb-make-one]").AttrOr("href", "")
		for _, want := range []string{"/repo/create?", "repo_type=pipeline", "repo_name=repo1-pipelines", "link_to=1", "auto_init=1"} {
			assert.Contains(t, make1, want)
		}
		item := doc.Find("[data-pb-link-menu] .link-action[data-pb-link-open]")
		assert.Equal(t, fmt.Sprintf("/user2/repo1/settings/pipelines/link?from=pipelines&ci_repo_id=%d", other.ID), item.AttrOr("data-url", ""), "Make one's way back opens its Link confirm")
		assert.Contains(t, item.AttrOr("data-modal-confirm-content", ""), "can change what runs here, with this repository's secrets")
		assert.Zero(t, doc.Find("[data-pb-new-file], #pb-files-app").Length(), "nothing makes a hidden store any more")
		doc = NewHTMLParser(t, MakeRequest(t, NewRequest(t, "GET", lone), http.StatusOK).Body)
		assert.Contains(t, doc.Find("[data-pipelines-empty]").Text(), "An admin of this repository links one.")
		assert.Zero(t, doc.Find("[data-pb-make-one], [data-pb-link-menu]").Length())

		// Make one: New repository with Pipeline picked comes back to the tab to link it, for the code repo's admins only
		doc = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", make1), http.StatusOK).Body)
		assert.Equal(t, "repo1-pipelines", doc.Find("#repo_name").AttrOr("value", ""))
		assert.Equal(t, "1", doc.Find("input[name=link_to]").AttrOr("value", ""))
		create := func(sess *TestSession, uid, name string) string {
			return sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/repo/create", map[string]string{"uid": uid, "repo_name": name, "repo_type": "pipeline", "link_to": "1"}), http.StatusSeeOther).Header().Get("Location")
		}
		assert.Equal(t, lone+"?link="+url.QueryEscape("user2/repo1-pipelines"), create(owner, "2", "repo1-pipelines"))
		made, err := anorak_model.IsPipelineRepo(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 2, LowerName: "repo1-pipelines"}).ID)
		require.NoError(t, err)
		assert.True(t, made)
		assert.Equal(t, "/user4/mine-pipelines", create(codeWriter, "4", "mine-pipelines"), "not an admin of repo1: the new repo's own page")

		// Link from the tab comes back to it, on the linked repo
		resp := owner.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/user2/repo1/settings/pipelines/link?from=pipelines&ci_repo_id=%d", other.ID), map[string]string{}), http.StatusOK)
		assert.Equal(t, lone+"?ci="+url.QueryEscape(other.FullName()), test.RedirectURL(resp))
		doc = NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", lone), http.StatusOK).Body)
		assert.Equal(t, other.FullName(), doc.Find(".pb-files .pb-sh[data-pb-group]").AttrOr("data-pb-group", ""))
	})
}
