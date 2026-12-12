// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPipelineNodeEditor serves the node page's form to code writers on a branch only, and applies edits to the
// draft a writer sends without writing anything.
func TestAnorakPipelineNodeEditor(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		const file = "pipelines/build.yaml"
		const content = "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n  check:\n    needs: build\n    runs-on: x\n    steps:\n      - run: make check\n"
		const actFile = "pipelines/act.yaml"
		act := "on: workflow_call\njobs:\n  act:\n    runs-on: x\n    steps:\n      - uses: user2/nodeedit-act/one@main\n      - uses: user2/nodeedit-act@main\n        with: {level: high}\n"
		_, ciRepo, sha := newAnorakRepos(t, user2, "nodeedit", map[string]string{file: content, actFile: act})
		require.NoError(t, repo_service.MakeRepoPrivate(ctx, ciRepo, true))
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ciRepo, user4, perm_model.AccessModeRead))
		writer, reader := loginUser(t, user2.Name), loginUser(t, user4.Name)
		page := "/" + ciRepo.FullName() + "/pipelines/" + file + "/check"

		editor := func(sess *TestSession, link string) map[string]any {
			doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body)
			var data map[string]any
			require.NoError(t, json.Unmarshal([]byte(doc.Find("#pb-node-editor").AttrOr("data-editor", "")), &data))
			return data
		}
		data := editor(writer, page)
		assert.Equal(t, "main", data["branch"])
		assert.NotEmpty(t, data["blob"])
		assert.Nil(t, data["read_only"])
		assert.Equal(t, "user4/"+ciRepo.Name, editor(reader, page)["fork"], "a reader drafts for their fork")
		archivedFork(t, user4, ciRepo)
		readOnly := editor(reader, page)
		assert.Equal(t, "no_fork", readOnly["read_only"])
		assert.Contains(t, readOnly["read_only_why"], "is archived")
		atCommit := editor(writer, page+"?ref_type=commit&ref="+sha)
		assert.Equal(t, []any{"not_branch", "commit " + sha[:10], "Edit the current version", page + "?ref=main&ref_type=branch"},
			[]any{atCommit["read_only"], atCommit["read_only_why"], atCommit["edit_at_label"], atCommit["edit_at"]}, "without a draft, its button opens the default branch")
		// a node only a writer's draft has: the page's form takes it from the draft
		shell := editor(writer, "/"+ciRepo.FullName()+"/pipelines/"+file+"/nope")
		assert.Nil(t, shell["view"])
		assert.Equal(t, "nope", shell["node"])
		reader.MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines/"+file+"/nope"), http.StatusNotFound)
		writer.MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines/"+file+"/nope?ref_type=commit&ref="+sha), http.StatusNotFound)

		edit := "/" + ciRepo.FullName() + "/pipelines/edit"
		body := func(branch, f string, ops ...anorak_service.NodeEditOp) map[string]any {
			return map[string]any{"branch": branch, "file": f, "node": "check", "content": content, "ops": ops}
		}
		timeout := anorak_service.NodeEditOp{Op: "set_field", Field: "timeout-minutes", Value: "45"}
		resp := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("main", file, timeout)), http.StatusOK)
		var got struct {
			Content string                  `json:"content"`
			View    anorak_service.NodeView `json:"view"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &got))
		assert.Contains(t, got.Content, "    timeout-minutes: 45\n")
		assert.Equal(t, "45", got.View.Job.Timeout)

		denied := reader.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("main", file, timeout)), NoExpectedStatus)
		assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, denied.Code, "readers who can't fork can't use the editor")
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("main", file, timeout)).SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("nope", file, timeout)), http.StatusNotFound)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("", file, timeout)), http.StatusNotFound)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("main", "pipelines/missing.yaml", timeout)), http.StatusOK) // a file only the changeset has
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("main", file+"/x.yaml", timeout)), http.StatusNotFound)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("main", ".gitea/workflows/x.txt", timeout)), http.StatusNotFound) // workflow files are YAML
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("main", "pipelines//x.yaml", timeout)), http.StatusNotFound)
		// its pages: writers get the shell the changeset fills, readers who can't propose a 404
		draftFile := "/" + ciRepo.FullName() + "/pipelines/new/a.yaml"
		assert.Nil(t, editor(writer, draftFile+"/first")["view"])
		reader.MakeRequest(t, NewRequest(t, "GET", draftFile+"/first"), http.StatusNotFound)
		doc := NewHTMLParser(t, writer.MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines?file=pipelines/new/a.yaml"), http.StatusOK).Body)
		assert.Contains(t, doc.Find("#pipeline-graph").AttrOr("data-editor", ""), `"draft_only":true`)
		assert.NotEmpty(t, doc.Find("#pb-files-app").AttrOr("data-files", ""))
		doc = NewHTMLParser(t, reader.MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines?file=pipelines/new/a.yaml"), http.StatusOK).Body)
		assert.Zero(t, doc.Find("#pipeline-graph").Length())
		assert.Zero(t, doc.Find("#pb-files-app").Length())

		// the file page's canvas: a new node after check, then check removed, its needs handed on
		canvas := func(ops ...anorak_service.FileEditOp) *httptest.ResponseRecorder {
			return writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, map[string]any{"branch": "main", "file": file, "content": content, "file_ops": ops}), NoExpectedStatus)
		}
		resp = canvas(anorak_service.FileEditOp{Op: "add_node", Kind: "approval", After: []string{"check"}}, anorak_service.FileEditOp{Op: "remove_node", Node: "check"})
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		var drawn struct {
			Content string `json:"content"`
			Added   string `json:"added"`
			Graph   struct {
				Graph pipeline.Graph `json:"graph"`
			} `json:"graph"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &drawn))
		assert.Equal(t, "approval", drawn.Added)
		assert.Contains(t, drawn.Content, "approvers: "+user2.Name)
		require.Len(t, drawn.Graph.Graph.Nodes, 2)
		assert.Equal(t, []string{"build"}, drawn.Graph.Graph.Nodes[1].Needs)
		// a workflow node may call a file only the changeset has, and it validates against that file
		overlay := map[string]any{"pipelines/new.yaml": map[string]any{"op": "create", "content": "on: workflow_call\njobs:\n  n:\n    runs-on: x\n    steps:\n      - run: n\n"}}
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, map[string]any{
			"branch": "main", "file": file, "content": content, "overlay": overlay,
			"file_ops": []anorak_service.FileEditOp{{Op: "add_node", Kind: "workflow", Uses: "./pipelines/new.yaml"}},
		}), http.StatusOK)
		var called struct {
			Graph struct {
				Errors []pipeline.Finding `json:"errors"`
			} `json:"graph"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &called))
		assert.Empty(t, called.Graph.Errors)
		mixed := body("main", file, timeout)
		mixed["node"] = ""
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, mixed), http.StatusBadRequest)
		denied = reader.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, map[string]any{"branch": "main", "file": file, "content": content, "file_ops": []anorak_service.FileEditOp{{Op: "remove_node", Node: "check"}}}), NoExpectedStatus)
		assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, denied.Code)

		refused := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("main", file, anorak_service.NodeEditOp{Op: "replace_node", Text: "  ship:\n    runs-on: x"})), http.StatusBadRequest)
		assert.Contains(t, refused.Body.String(), "rename check on the canvas instead")
		huge := body("main", file, timeout)
		huge["content"] = strings.Repeat("#", anorak_service.MaxPipelineFileSize+1)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, huge), http.StatusBadRequest)
		huge["content"] = strings.Repeat("#", 2*anorak_service.MaxPipelineFileSize)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, huge), http.StatusBadRequest)

		// an action on this instance shows its inputs only to those who can read its repo, whatever the cache holds
		defer test.MockVariableValue(&setting.Actions.DefaultActionsURL, "self")()
		actRepo, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "nodeedit-act", AutoInit: true, Readme: "Default", DefaultBranch: "main", IsPrivate: true}, true)
		require.NoError(t, err)
		_, err = files_service.ChangeRepoFiles(ctx, actRepo, user2, &files_service.ChangeRepoFilesOptions{OldBranch: "main", Files: []*files_service.ChangeRepoFile{
			{Operation: "create", TreePath: "action.yml", ContentReader: strings.NewReader("inputs:\n  level: {default: low}\n")},
			{Operation: "create", TreePath: "one/action.yml", ContentReader: strings.NewReader("inputs:\n  name: {}\n")},
		}})
		require.NoError(t, err)
		steps := func(sess *TestSession) []anorak_service.NodeStepView {
			doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines/"+actFile+"/act"), http.StatusOK).Body)
			var data struct {
				View anorak_service.NodeView `json:"view"`
			}
			require.NoError(t, json.Unmarshal([]byte(doc.Find("#pb-node-editor").AttrOr("data-editor", "")), &data))
			require.NotNil(t, data.View.Job)
			return data.View.Job.Steps
		}
		first := steps(reader)
		assert.Equal(t, "unreadable", first[0].InputsNote, "user4 can't read the action's repo")
		assert.Equal(t, "unreadable", first[1].InputsNote)
		assert.Equal(t, "level", first[1].With[0].Name, "its with: keys still show")
		owner := steps(writer)
		assert.Empty(t, owner[0].InputsNote, "a refusal isn't cached for others")
		assert.Equal(t, "name", owner[0].With[0].Name)
		level := owner[1].With[0]
		assert.Equal(t, []any{"level", "high", "low", true}, []any{level.Name, level.Value, level.Default, level.FromAction})
		assert.Equal(t, "unreadable", steps(reader)[1].InputsNote, "a cached read doesn't reach someone who can't read the repo")

		ciRepo.IsArchived = true
		require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(ctx, ciRepo, "is_archived"))
		archived := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", edit, body("main", file, timeout)), NoExpectedStatus)
		assert.NotEqual(t, http.StatusOK, archived.Code, "an archived repo takes no edits")
		assert.Equal(t, "archived", editor(writer, page)["read_only"])
	})
}
