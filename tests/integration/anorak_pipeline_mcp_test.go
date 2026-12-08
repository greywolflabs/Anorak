// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"
	files_service "gitea.dev/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPipelineMCPTools lists a CI repo's MCP tools on a code repo's node page for people who can change the code
// repo's Actions only, and its secret names and Test connection for people who can change its code and Actions.
func TestAnorakPipelineMCPTools(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		defer test.MockVariableValue(&setting.Security.AllowedHostList, "loopback")()
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		srv, _, lists := nodeMCPServer(t)
		const file = "pipelines/notify.yaml"
		code, ci, _ := newAnorakRepos(t, user2, "mcppick", map[string]string{
			file:            "on: workflow_call\njobs:\n  notify:\n    runs-on: anorak\n    steps:\n      - uses: anorak/tool@v1\n        with:\n          tool: team.lookup\n          q: otter\n",
			"mcp/team.yaml": "url: " + srv.URL + "/mcp\ndescription: Team tools\n",
		})
		_, err := anorak_model.AddCILink(ctx, code.ID, ci.ID, user2.ID)
		require.NoError(t, err)
		_, err = db.GetEngine(ctx).Where("repo_id = ?", ci.ID).Cols("created_for_repo_id").Update(&anorak_model.PipelineRepo{CreatedFor: code.ID}) // its own store, the list's only one
		require.NoError(t, err)
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, code, user4, perm_model.AccessModeRead))
		writer, reader := loginUser(t, user2.Name), loginUser(t, user4.Name)

		mcpData := func(sess *TestSession, link string) map[string]any {
			doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body)
			var data struct {
				MCP map[string]any `json:"mcp"`
			}
			require.NoError(t, json.Unmarshal([]byte(doc.Find("#pb-node-editor").AttrOr("data-editor", "")), &data))
			return data.MCP
		}
		page := "/" + code.FullName() + "/pipelines/" + file + "/notify?ci=" + url.QueryEscape(ci.FullName())
		m := mcpData(writer, page)
		assert.Equal(t, []any{map[string]any{"name": "team", "description": "Team tools"}}, m["servers"])
		link, _ := m["tools_link"].(string)
		require.Contains(t, link, "/"+code.FullName()+"/pipelines/mcp-tools?")

		var list anorak_service.MCPToolList
		require.NoError(t, json.Unmarshal(writer.MakeRequest(t, NewRequest(t, "POST", link+"team"), http.StatusOK).Body.Bytes(), &list))
		require.Empty(t, list.Error)
		require.Len(t, list.Tools, 3)
		assert.Equal(t, "team.lookup", list.Tools[1].Name)
		assert.Equal(t, "q", list.Tools[1].Fields[0].Name)
		assert.True(t, list.Tools[1].Fields[0].Required)
		assert.EqualValues(t, 1, lists.Load())
		writer.MakeRequest(t, NewRequest(t, "POST", link+"Bad.Name"), http.StatusNotFound)
		assert.NotEqual(t, http.StatusOK, writer.MakeRequest(t, NewRequest(t, "GET", link+"team"), NoExpectedStatus).Code, "a GET lists nothing")
		crossSite := NewRequest(t, "POST", link+"team")
		crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
		writer.MakeRequest(t, crossSite, http.StatusForbidden)

		assert.Equal(t, "no_actions_write", mcpData(reader, page)["off"], "a code reader sees the servers, not their tools")
		reader.MakeRequest(t, NewRequest(t, "POST", link+"team"), http.StatusForbidden)
		writer.MakeRequest(t, NewRequest(t, "GET", "/"+ci.FullName()+"/pipelines/"+file+"/notify"), http.StatusFound) // a store's own tab is its code repo's
		writer.MakeRequest(t, NewRequest(t, "POST", "/"+ci.FullName()+"/pipelines/mcp-tools?server=team"), http.StatusNotFound)
		assert.EqualValues(t, 1, lists.Load())

		// secret names and Test connection: for people who can change the code repo's code and Actions, on its tab
		for _, s := range []struct {
			owner, repo int64
			name        string
		}{{0, code.ID, "TEAM_TOKEN"}, {user2.ID, 0, "OWNER_TOKEN"}} {
			_, err := secret_model.InsertEncryptedSecret(ctx, s.owner, s.repo, s.name, "value", "")
			require.NoError(t, err)
		}
		editorData := func(sess *TestSession, link, selector, attr string) map[string]any {
			doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body)
			var data map[string]any
			require.NoError(t, json.Unmarshal([]byte(doc.Find(selector).AttrOr(attr, "")), &data))
			return data
		}
		names := []any{map[string]any{"name": "OWNER_TOKEN", "from": "user2 (owner)"}, map[string]any{"name": "TEAM_TOKEN", "from": code.FullName()}}
		builder := "/" + code.FullName() + "/pipelines?ci=" + url.QueryEscape(ci.FullName())
		assert.Equal(t, names, editorData(writer, builder, "#pb-files-app", "data-files")["secret_names"])
		assert.NotContains(t, editorData(reader, builder, "#pb-files-app", "data-files"), "secret_names")
		serverPage := "/" + code.FullName() + "/pipelines/mcp/team.yaml?ci=" + url.QueryEscape(ci.FullName())
		w := editorData(writer, serverPage, "#pb-mcp-server-editor", "data-editor")
		assert.Equal(t, names, w["secret_names"])
		testLink, _ := w["test_link"].(string)
		require.Contains(t, testLink, "/"+code.FullName()+"/pipelines/mcp-test?")
		draft := map[string]any{"file": "mcp/team.yaml", "content": "url: " + srv.URL + "/mcp\n"}
		var check anorak_service.MCPCheck
		require.NoError(t, json.Unmarshal(writer.MakeRequest(t, NewRequestWithJSON(t, "POST", testLink, draft), http.StatusOK).Body.Bytes(), &check))
		require.Empty(t, check.Error)
		assert.Equal(t, 3, check.Total)
		assert.EqualValues(t, 2, lists.Load())
		crossSite = NewRequestWithJSON(t, "POST", testLink, draft)
		crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
		writer.MakeRequest(t, crossSite, http.StatusForbidden)

		// the same over the API: the draft, or the file as the CI repo has it (none here), for the same people
		apiTest := "/api/v1/repos/" + code.FullName() + "/pipelines/mcp-test"
		writerToken := getUserToken(t, user2.Name, auth_model.AccessTokenScopeWriteRepository)
		apiDraft := map[string]any{"ci_repo": ci.FullName(), "file": "mcp/team.yaml", "content": "url: " + srv.URL + "/mcp\n"}
		var apiCheck anorak_service.MCPCheck
		require.NoError(t, json.Unmarshal(MakeRequest(t, NewRequestWithJSON(t, "POST", apiTest, apiDraft).AddTokenAuth(writerToken), http.StatusOK).Body.Bytes(), &apiCheck))
		assert.Equal(t, 3, apiCheck.Total)
		assert.EqualValues(t, 3, lists.Load())
		MakeRequest(t, NewRequestWithJSON(t, "POST", apiTest, map[string]any{"file": "mcp/nope.yaml"}).AddTokenAuth(writerToken), http.StatusNotFound)
		MakeRequest(t, NewRequestWithJSON(t, "POST", apiTest, map[string]any{"ci_repo": "user2/nope", "file": "mcp/team.yaml"}).AddTokenAuth(writerToken), http.StatusUnprocessableEntity)
		MakeRequest(t, NewRequestWithJSON(t, "POST", apiTest, apiDraft).AddTokenAuth(getUserToken(t, user4.Name, auth_model.AccessTokenScopeWriteRepository)), http.StatusForbidden)
		assert.EqualValues(t, 3, lists.Load())

		r := editorData(reader, serverPage, "#pb-mcp-server-editor", "data-editor")
		assert.Empty(t, r["read_only"], "the reader edits the server")
		assert.NotContains(t, r, "secret_names")
		assert.NotContains(t, r, "test_link")
		assert.Contains(t, r["test_off"], "Only people who can change "+code.FullName())
		reader.MakeRequest(t, NewRequestWithJSON(t, "POST", testLink, draft), http.StatusForbidden)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ci.FullName()+"/pipelines/mcp-test", draft), http.StatusNotFound)
		assert.EqualValues(t, 3, lists.Load())

		require.NoError(t, repo_model.SetArchiveRepoState(ctx, code, true))
		archived := editorData(writer, serverPage, "#pb-mcp-server-editor", "data-editor")
		assert.NotContains(t, archived, "test_link")
		assert.Contains(t, archived["test_off"], code.FullName()+" is archived")
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", testLink, draft), http.StatusNotFound)
		MakeRequest(t, NewRequestWithJSON(t, "POST", apiTest, apiDraft).AddTokenAuth(writerToken), http.StatusForbidden)
		assert.EqualValues(t, 3, lists.Load(), "an archived code repo's secrets aren't used")
		require.NoError(t, repo_model.SetArchiveRepoState(ctx, code, false))
	})
}

// TestAnorakPipelineMCPAllow gives, sees changed and removes a person's own allowance of a program server.
func TestAnorakPipelineMCPAllow(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		const file = "mcp/github.yaml"
		_, ci, sha := newAnorakRepos(t, user2, "mcpallow", map[string]string{file: "command: npx\nargs: [-y, pkg@1]\nenv:\n  TOKEN: ${{ secrets.GH }}\n"})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, ci, user4, perm_model.AccessModeRead))
		writer, reader := loginUser(t, user2.Name), loginUser(t, user4.Name)
		page := "/" + ci.FullName() + "/pipelines/" + file
		data := func(sess *TestSession) map[string]any {
			doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body)
			var d map[string]any
			require.NoError(t, json.Unmarshal([]byte(doc.Find("#pb-mcp-server-editor").AttrOr("data-editor", "")), &d))
			return d
		}
		allowOf := func(d map[string]any) map[string]any {
			allow, ok := d["allow"].(map[string]any)
			require.True(t, ok, "the page has the viewer's allowance")
			return allow
		}
		d := data(writer)
		allow := allowOf(d)
		assert.Equal(t, "none", allow["state"])
		assert.Equal(t, map[string]any{"command": "npx", "args": []any{"-y", "pkg@1"}, "env": []any{[]any{"TOKEN", "${{ secrets.GH }}"}}}, allow["program"])
		link, _ := d["allow_link"].(string)
		req := map[string]any{"file": file, "commit": sha, "digest": allow["digest"]}

		stale := map[string]any{"file": file, "commit": sha, "digest": "0"}
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, stale), http.StatusConflict)
		var view anorak_service.MCPAllowanceView
		require.NoError(t, json.Unmarshal(writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, req), http.StatusOK).Body.Bytes(), &view))
		assert.Equal(t, "allowed", view.State)
		assert.Equal(t, "none", allowOf(data(reader))["state"], "only the person who gave it")
		reader.MakeRequest(t, NewRequestWithJSON(t, "POST", link, req), http.StatusOK)
		crossSite := NewRequestWithJSON(t, "POST", link, req)
		crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
		writer.MakeRequest(t, crossSite, http.StatusForbidden)

		_, err := files_service.ChangeRepoFiles(ctx, ci, user2, &files_service.ChangeRepoFilesOptions{OldBranch: "main", Files: []*files_service.ChangeRepoFile{
			{Operation: "update", TreePath: file, ContentReader: strings.NewReader("command: npx\nargs: [-y, pkg@2]\nenv:\n  TOKEN: ${{ secrets.GH }}\n")},
		}})
		require.NoError(t, err)
		changed := allowOf(data(writer))
		assert.Equal(t, "changed", changed["state"])
		assert.Equal(t, map[string]any{"command": "npx", "args": []any{"-y", "pkg@1"}, "env": []any{[]any{"TOKEN", "${{ secrets.GH }}"}}}, changed["allowed"])

		require.NoError(t, json.Unmarshal(writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"file": file, "commit": sha, "remove": true}), http.StatusOK).Body.Bytes(), &view))
		assert.Equal(t, "none", view.State)
		digest, _ := changed["digest"].(string)
		ok, err := anorak_model.MCPProgramAllowed(ctx, user4.ID, ci.ID, "github", digest)
		require.NoError(t, err)
		assert.False(t, ok, "user4's yes was for the old version")

		// the same over the API, each person their own
		apiAllow := "/api/v1/repos/" + ci.FullName() + "/pipelines/mcp-servers/github/allowance"
		token := getUserToken(t, user2.Name, auth_model.AccessTokenScopeWriteRepository)
		read := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", apiAllow).AddTokenAuth(token), http.StatusOK), &api.MCPAllowance{})
		assert.Equal(t, []any{"none", digest, []string{"-y", "pkg@2"}}, []any{read.State, read.Digest, read.Program.Args})
		MakeRequest(t, NewRequestWithJSON(t, "PUT", apiAllow, map[string]any{"digest": "0"}).AddTokenAuth(token), http.StatusConflict)
		allowed := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", apiAllow, map[string]any{"digest": digest}).AddTokenAuth(token), http.StatusOK), &api.MCPAllowance{})
		assert.Equal(t, "allowed", allowed.State)
		require.NotNil(t, allowed.AllowedAt)
		old := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", apiAllow+"?ref_type=commit&ref="+sha).AddTokenAuth(token), http.StatusOK), &api.MCPAllowance{})
		assert.Equal(t, "changed", old.State, "the first commit's program isn't the one allowed")
		ok, err = anorak_model.MCPProgramAllowed(ctx, user4.ID, ci.ID, "github", digest)
		require.NoError(t, err)
		assert.False(t, ok, "user2's allowance is theirs alone")
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/"+ci.FullName()+"/pipelines/mcp-servers/nope/allowance").AddTokenAuth(token), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "DELETE", apiAllow).AddTokenAuth(token), http.StatusNoContent)
		ok, err = anorak_model.MCPProgramAllowed(ctx, user2.ID, ci.ID, "github", digest)
		require.NoError(t, err)
		assert.False(t, ok)
	})
}
