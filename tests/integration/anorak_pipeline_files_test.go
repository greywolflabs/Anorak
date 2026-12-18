// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPipelineFileOps renames a called file (rewriting its caller) and deletes another in the changeset, refuses
// deleting a called file, and proposes all of it as one commit; a delete leaving a caller behind can't be proposed.
func TestAnorakPipelineFileOps(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		deploy := "on: workflow_call\njobs:\n  d:\n    runs-on: x\n    steps:\n      - run: d\n"
		build := "on: push\njobs:\n  ship:\n    uses: ./deploy.yaml\n"
		_, ciRepo, sha := newAnorakRepos(t, user2, "fileops", map[string]string{"deploy.yaml": deploy, "build.yaml": build, "lone.yaml": "jobs:\n  l:\n    runs-on: x\n    steps:\n      - run: l\n"})
		writer := loginUser(t, user2.Name)
		op := func(status int, body map[string]any) (anorak_service.FileOpResult, string) {
			body["branch"] = "main"
			resp := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", "/"+ciRepo.FullName()+"/pipelines/files", body), status)
			var res anorak_service.FileOpResult
			_ = json.Unmarshal(resp.Body.Bytes(), &res)
			return res, resp.Body.String()
		}

		_, refused := op(http.StatusBadRequest, map[string]any{"op": "delete", "path": "deploy.yaml", "drafts": map[string]any{}})
		assert.Contains(t, refused, "build.yaml calls it (node ship): remove that node first")
		op(http.StatusBadRequest, map[string]any{"op": "rename", "path": "deploy.yaml", "to": "lone.yaml", "drafts": map[string]any{}})

		renamed, _ := op(http.StatusOK, map[string]any{"op": "rename", "path": "deploy.yaml", "to": "ops/deploy.yaml", "drafts": map[string]any{}})
		assert.Equal(t, []anorak_service.FileCaller{{File: "build.yaml", Node: "ship"}}, renamed.Callers)
		require.Contains(t, renamed.Entries, "deploy.yaml")
		assert.Nil(t, renamed.Entries["deploy.yaml"])
		moved := renamed.Entries["ops/deploy.yaml"]
		require.NotNil(t, moved)
		assert.Equal(t, anorak_service.FileDraft{Op: "rename", From: "deploy.yaml", Content: deploy, Original: deploy, Blob: moved.Blob}, *moved)
		caller := renamed.Entries["build.yaml"]
		require.NotNil(t, caller)
		assert.Equal(t, strings.Replace(build, "./deploy.yaml", "./ops/deploy.yaml", 1), caller.Content)

		drafts := map[string]any{"ops/deploy.yaml": moved, "build.yaml": caller}
		deleted, _ := op(http.StatusOK, map[string]any{"op": "delete", "path": "lone.yaml", "drafts": drafts})
		gone := deleted.Entries["lone.yaml"]
		require.NotNil(t, gone)
		assert.Equal(t, "delete", gone.Op)
		back, _ := op(http.StatusOK, map[string]any{"op": "rename", "path": "ops/deploy.yaml", "to": "deploy.yaml", "drafts": drafts})
		assert.Equal(t, "update", back.Entries["deploy.yaml"].Op, "renamed back to where it started")
		again, _ := op(http.StatusOK, map[string]any{"op": "rename", "path": "ops/deploy.yaml", "to": "c.yaml", "drafts": drafts})
		assert.Equal(t, "deploy.yaml", again.Entries["c.yaml"].From, "a → b → c is one rename from a")
		assert.Contains(t, again.Entries["build.yaml"].Content, "uses: ./c.yaml", "a caller already in the changes is rewritten again")
		_, refused = op(http.StatusBadRequest, map[string]any{"op": "delete", "path": "ops/deploy.yaml", "drafts": map[string]any{"ops/deploy.yaml": moved}})
		assert.Contains(t, refused, "build.yaml calls it (node ship)", "build.yaml still calls the old path")
		lone, _ := op(http.StatusOK, map[string]any{"op": "rename", "path": "lone.yaml", "to": "solo.yaml", "drafts": map[string]any{}})
		dropped, _ := op(http.StatusOK, map[string]any{"op": "delete", "path": "solo.yaml", "drafts": map[string]any{"solo.yaml": lone.Entries["solo.yaml"]}})
		assert.Nil(t, dropped.Entries["solo.yaml"])
		assert.Equal(t, "delete", dropped.Entries["lone.yaml"].Op, "deleting a renamed file deletes its old path")
		assert.Equal(t, lone.Entries["solo.yaml"].Content, dropped.Entries["lone.yaml"].Content, "keeping its content for its page")
		newFile := map[string]any{"new.yaml": map[string]any{"op": "create", "content": "jobs:\n"}}
		rekeyed, _ := op(http.StatusOK, map[string]any{"op": "rename", "path": "new.yaml", "to": "x.yaml", "drafts": newFile})
		assert.Equal(t, "create", rekeyed.Entries["x.yaml"].Op, "a new file just changes its key")
		_, refused = op(http.StatusBadRequest, map[string]any{"op": "create", "path": "y.yaml", "drafts": map[string]any{"z.yaml": map[string]any{"op": "delete", "from": "lone.yaml"}}})
		assert.Contains(t, refused, "only a renamed file has a from")
		_, refused = op(http.StatusBadRequest, map[string]any{"op": "copy", "path": "y.yaml", "source": "lone.yaml", "drafts": map[string]any{"lone.yaml": map[string]any{"op": "delete", "content": "x"}}})
		assert.Contains(t, refused, "lone.yaml is removed in your changes")
		kept, _ := op(http.StatusOK, map[string]any{"op": "keep", "path": "nodes/check-browser-copy.yaml", "content": "kind: tool\n", "drafts": map[string]any{"lone.yaml": map[string]any{"op": "delete", "content": ""}}})
		assert.Equal(t, "create", kept.Entries["nodes/check-browser-copy.yaml"].Op, "Keep both: a node file, beside a file the changes delete")
		assert.NotNil(t, kept.Entries["nodes/check-browser-copy.yaml"].Node)
		_, refused = op(http.StatusBadRequest, map[string]any{"op": "keep", "path": "lone.yaml", "content": "x", "drafts": map[string]any{}})
		assert.Contains(t, refused, "lone.yaml exists: pick another name")
		_, refused = op(http.StatusBadRequest, map[string]any{"op": "keep", "path": "runners/x.yaml", "content": "x", "drafts": map[string]any{}})
		assert.Contains(t, refused, "isn't a pipeline, node or MCP server file's path")

		files := []map[string]any{
			{"path": "ops/deploy.yaml", "op": "rename", "from": "deploy.yaml", "content": moved.Content, "blob": moved.Blob},
			{"path": "build.yaml", "op": "update", "content": caller.Content, "blob": caller.Blob},
			{"path": "lone.yaml", "op": "delete", "blob": gone.Blob},
		}
		link := "/" + ciRepo.FullName() + "/pipelines/propose"
		resp := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": files, "check": true}), http.StatusOK)
		var check anorak_service.ProposalCheck
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
		require.Len(t, check.Files, 3)
		assert.Equal(t, "deploy.yaml", check.Files[0].From)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": files, "new_branch": "pipeline/move", "title": check.Title}), http.StatusOK)

		gitRepo, err := git.OpenRepository(ctx, ciRepo)
		require.NoError(t, err)
		defer gitRepo.Close()
		head, err := gitRepo.GetBranchCommit(ctx, "pipeline/move")
		require.NoError(t, err)
		parent, err := head.ParentID(0)
		require.NoError(t, err)
		assert.Equal(t, sha, parent.String(), "one commit")
		changed, err := gitRepo.GetFilesChangedBetween(ctx, sha, head.ID.String())
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"deploy.yaml", "ops/deploy.yaml", "build.yaml", "lone.yaml"}, changed)
		got, err := anorak_service.ReadPipelineSource(ctx, ciRepo, head.ID.String(), "ops/deploy.yaml")
		require.NoError(t, err)
		assert.Equal(t, deploy, string(got))
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: ciRepo.ID, HeadBranch: "pipeline/move"})
		require.NoError(t, pr.LoadIssue(ctx))
		assert.Contains(t, pr.Issue.Content, "renames `deploy.yaml` to `ops/deploy.yaml`")
		assert.Contains(t, pr.Issue.Content, "removes `lone.yaml`")

		// a file in the changes still calling a removed path fails validation
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "check": true, "files": []map[string]any{
			{"path": "deploy.yaml", "op": "delete", "blob": moved.Blob},
			{"path": "build.yaml", "op": "update", "content": "on: push\njobs:\n  ship:\n    needs: []\n    uses: ./deploy.yaml\n", "blob": caller.Blob},
		}}), http.StatusUnprocessableEntity)
		assert.Contains(t, resp.Body.String(), `"file":"build.yaml"`)

		// a delete that leaves build.yaml calling it is refused, with build.yaml's node linked
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{
			"branch": "main", "check": true,
			"files": []map[string]any{{"path": "deploy.yaml", "op": "delete", "blob": moved.Blob}},
		}), http.StatusUnprocessableEntity)
		var invalid struct {
			Errors []anorak_service.ProposalFinding `json:"errors"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &invalid))
		assert.Equal(t, []anorak_service.ProposalFinding{{File: "build.yaml", Node: "ship", Field: "jobs.ship.uses", Message: "calls deploy.yaml, which these changes remove"}}, invalid.Errors)
	})
}

// TestAnorakPipelineNodeFiles lists node files under Your nodes and in + Add node, opens a node file's page, edits it
// as YAML, adds a custom node, makes, renames and deletes node files in the changeset, and proposes a node file with a
// pipeline file in one commit; a node file change that breaks a pipeline using it can't be proposed.
func TestAnorakPipelineNodeFiles(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		files := map[string]string{
			"review.yaml":       "on: push\njobs:\n  security:\n    runs-on: anorak\n    steps:\n      - uses: ./nodes/security-review.yaml\n        with:\n          fail-on: medium\n",
			"nodes/broken.yaml": "runs:\n  using: anorak/approval@v1\n",
		}
		for _, name := range []string{"security-review", "release-notes", "comment-findings"} {
			b, err := os.ReadFile("../../modules/anorak/pipeline/testdata/nodes/" + name + ".yaml")
			require.NoError(t, err)
			files["nodes/"+name+".yaml"] = string(b)
		}
		_, ciRepo, sha := newAnorakRepos(t, user2, "nodefiles", files)
		base := "/" + ciRepo.FullName() + "/pipelines"
		writer, reader := loginUser(t, user2.Name), loginUser(t, "user4")
		archivedFork(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), ciRepo) // a reader who can't propose

		page := writer.MakeRequest(t, NewRequest(t, "GET", base+"?ref_type=branch&ref=main"), http.StatusOK).Body.String()
		order := []string{">security-review<", ">release-notes<", ">comment-findings<", ">broken<"}
		for i := 1; i < len(order); i++ {
			assert.Less(t, strings.Index(page, order[i-1]), strings.Index(page, order[i]), "kind order, broken last")
		}
		assert.Contains(t, page, "agent · used by 1 node")
		assert.Contains(t, page, "prompt · not used yet")
		assert.Contains(t, page, "1 agent · 1 prompt · 1 tool, shown in")
		assert.Contains(t, page, "· 1 broken")
		assert.Contains(t, page, "From "+ciRepo.FullName()+" nodes/")
		assert.Contains(t, page, `./nodes/comment-findings.yaml`)
		assert.NotContains(t, page, `./nodes/broken.yaml`, "+ Add node leaves out a node file that doesn't validate")
		assert.Contains(t, reader.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body.String(), "4 node files in nodes/")

		nodePage := reader.MakeRequest(t, NewRequest(t, "GET", base+"/nodes/security-review.yaml?file=review.yaml&node=security"), http.StatusOK).Body.String()
		assert.Contains(t, nodePage, "Agent node file")
		assert.Contains(t, nodePage, "sets fail-on")
		assert.Contains(t, nodePage, "← security")
		reader.MakeRequest(t, NewRequest(t, "GET", base+"/nodes/missing.yaml"), http.StatusNotFound)
		writer.MakeRequest(t, NewRequest(t, "GET", base+"/nodes/missing.yaml"), http.StatusOK) // a node file only the changeset has

		type editAnswer struct {
			Content string                      `json:"content"`
			Added   string                      `json:"added"`
			View    anorak_service.NodeFileView `json:"view"`
			Node    anorak_service.NodeFileMeta `json:"node"`
		}
		edit := func(s *TestSession, status int, body map[string]any) editAnswer {
			body["branch"] = "main"
			resp := s.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/edit", body), status)
			var out editAnswer
			_ = json.Unmarshal(resp.Body.Bytes(), &out)
			return out
		}
		review := files["review.yaml"]
		changed := strings.Replace(files["nodes/security-review.yaml"], "fails on one", "fails on the first one", 1)
		got := edit(writer, http.StatusOK, map[string]any{"file": "nodes/security-review.yaml", "content": changed})
		assert.EqualValues(t, "agent", got.View.Kind)
		assert.Empty(t, got.View.Findings)
		assert.Equal(t, anorak_service.NodeFileMeta{Kind: "agent", Title: "Security review", Valid: true}, got.Node)
		got = edit(writer, http.StatusOK, map[string]any{"file": "nodes/security-review.yaml", "content": "runs:\n  using: anorak/agent@v1\n"})
		assert.NotEmpty(t, got.View.Findings, "engine and prompt are missing")
		denied := reader.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/edit", map[string]any{"branch": "main", "file": "nodes/security-review.yaml", "content": changed}), NoExpectedStatus)
		assert.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, denied.Code)

		added := edit(writer, http.StatusOK, map[string]any{"file": "review.yaml", "content": review, "file_ops": []map[string]any{{"op": "add_node", "kind": "custom", "uses": "./nodes/release-notes.yaml", "after": []string{"security"}}}})
		assert.Equal(t, "release-notes", added.Added)
		assert.Contains(t, added.Content, "uses: ./nodes/release-notes.yaml")
		edit(writer, http.StatusBadRequest, map[string]any{"file": "review.yaml", "content": review, "file_ops": []map[string]any{{"op": "add_node", "kind": "custom", "uses": "./nodes/broken.yaml"}}})
		fresh := "runs:\n  using: anorak/prompt@v1\n  with:\n    engine: claude\n    prompt: hi\n"
		edit(writer, http.StatusOK, map[string]any{"file": "review.yaml", "content": review, "overlay": map[string]any{"nodes/fresh.yaml": map[string]any{"op": "create", "content": fresh}}, "file_ops": []map[string]any{{"op": "add_node", "kind": "custom", "uses": "./nodes/fresh.yaml"}}})

		op := func(status int, body map[string]any) (anorak_service.FileOpResult, string) {
			body["branch"] = "main"
			resp := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/files", body), status)
			var res anorak_service.FileOpResult
			_ = json.Unmarshal(resp.Body.Bytes(), &res)
			return res, resp.Body.String()
		}
		made, _ := op(http.StatusOK, map[string]any{"op": "create", "path": "nodes/lint.yaml", "kind": "tool", "drafts": map[string]any{}})
		assert.Equal(t, "create", made.Entries["nodes/lint.yaml"].Op)
		assert.Contains(t, made.Entries["nodes/lint.yaml"].Content, "using: anorak/tool@v1")
		assert.Equal(t, &anorak_service.NodeFileMeta{Kind: "tool", Title: "lint", Valid: true}, made.Entries["nodes/lint.yaml"].Node)
		_, refused := op(http.StatusBadRequest, map[string]any{"op": "create", "path": "nodes/lint.yaml", "drafts": map[string]any{}})
		assert.Contains(t, refused, "start it from a blank agent, prompt or tool node")
		_, refused = op(http.StatusBadRequest, map[string]any{"op": "delete", "path": "nodes/security-review.yaml", "drafts": map[string]any{}})
		assert.Contains(t, refused, "review.yaml uses it (node security): remove that node first")
		op(http.StatusBadRequest, map[string]any{"op": "rename", "path": "nodes/security-review.yaml", "to": "security.yaml", "drafts": map[string]any{}})
		renamed, _ := op(http.StatusOK, map[string]any{"op": "rename", "path": "nodes/security-review.yaml", "to": "nodes/sec.yaml", "drafts": map[string]any{}})
		assert.Equal(t, []anorak_service.FileCaller{{File: "review.yaml", Node: "security"}}, renamed.Callers)
		assert.Equal(t, "rename", renamed.Entries["nodes/sec.yaml"].Op)
		assert.True(t, renamed.Entries["nodes/sec.yaml"].Node.Valid)
		assert.Equal(t, strings.Replace(review, "./nodes/security-review.yaml", "./nodes/sec.yaml", 1), renamed.Entries["review.yaml"].Content)
		gone, _ := op(http.StatusOK, map[string]any{"op": "delete", "path": "nodes/release-notes.yaml", "drafts": map[string]any{}})
		assert.Equal(t, "delete", gone.Entries["nodes/release-notes.yaml"].Op)

		propose := base + "/propose"
		nodeBlob, reviewBlob := renamed.Entries["nodes/sec.yaml"].Blob, renamed.Entries["review.yaml"].Blob
		both := []map[string]any{
			{"path": "nodes/security-review.yaml", "op": "update", "content": changed, "blob": nodeBlob},
			{"path": "review.yaml", "op": "update", "content": strings.Replace(review, "medium", "high", 1), "blob": reviewBlob},
		}
		resp := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", propose, map[string]any{"branch": "main", "files": both, "check": true}), http.StatusOK)
		var check anorak_service.ProposalCheck
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
		assert.Equal(t, []anorak_service.FileCaller{{File: "review.yaml", Node: "security"}}, check.Files[0].UsedBy)
		writer.MakeRequest(t, NewRequestWithJSON(t, "POST", propose, map[string]any{"branch": "main", "files": both, "new_branch": "pipeline/nodes", "title": check.Title}), http.StatusOK)
		gitRepo, err := git.OpenRepository(ctx, ciRepo)
		require.NoError(t, err)
		defer gitRepo.Close()
		head, err := gitRepo.GetBranchCommit(ctx, "pipeline/nodes")
		require.NoError(t, err)
		diff, err := gitRepo.GetFilesChangedBetween(ctx, sha, head.ID.String())
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"nodes/security-review.yaml", "review.yaml"}, diff, "one commit with both files")

		// renaming the input review.yaml sets breaks it, so the node file alone can't be proposed
		broken := strings.ReplaceAll(files["nodes/security-review.yaml"], "fail-on", "fail-at")
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", propose, map[string]any{"branch": "main", "check": true, "files": []map[string]any{
			{"path": "nodes/security-review.yaml", "op": "update", "content": broken, "blob": nodeBlob},
		}}), http.StatusUnprocessableEntity)
		var invalid struct {
			Errors []anorak_service.ProposalFinding `json:"errors"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &invalid))
		require.NotEmpty(t, invalid.Errors)
		assert.Equal(t, "review.yaml", invalid.Errors[0].File)
		assert.Equal(t, "security", invalid.Errors[0].Node)
	})
}

// TestAnorakPipelineMCPServers lists MCP servers in the builder, opens a server's page, adds one, edits its form,
// refuses deleting a used one, renames one (rewriting the tool and agent nodes naming its tools) and refuses
// proposing a removed server that nodes still use.
func TestAnorakPipelineMCPServers(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		slack, err := os.ReadFile("../../modules/anorak/pipeline/testdata/mcp/slack.yaml")
		require.NoError(t, err)
		notify := "on: push\njobs:\n  notify:\n    runs-on: anorak\n    steps:\n      - uses: anorak/tool@v1\n        with:\n          tool: slack.post_message\n"
		triage := "runs:\n  using: anorak/agent@v1\n  with:\n    engine: claude\n    prompt: Triage it\n    tools: read_issue, slack.search\n"
		_, ciRepo, _ := newAnorakRepos(t, user2, "mcpservers", map[string]string{"mcp/slack.yaml": string(slack), "notify.yaml": notify, "nodes/triage.yaml": triage})
		base := "/" + ciRepo.FullName() + "/pipelines"
		writer, reader := loginUser(t, user2.Name), loginUser(t, "user4")
		archivedFork(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), ciRepo) // a reader who can't propose

		page := writer.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body.String()
		assert.Contains(t, page, "MCP servers")
		assert.Contains(t, page, "Team Slack · used by 2 nodes")
		assert.Contains(t, page, `id="pb-mcp-add"`)
		assert.NotContains(t, reader.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body.String(), `id="pb-mcp-add"`)

		server := reader.MakeRequest(t, NewRequest(t, "GET", base+"/mcp/slack.yaml?file=notify.yaml"), http.StatusOK).Body.String()
		assert.Contains(t, server, "← notify.yaml")
		assert.Contains(t, server, "slack.post_message")
		assert.Contains(t, server, "nodes/triage.yaml")
		reader.MakeRequest(t, NewRequest(t, "GET", base+"/mcp/jira.yaml"), http.StatusNotFound)
		writer.MakeRequest(t, NewRequest(t, "GET", base+"/mcp/jira.yaml"), http.StatusOK) // a server only the changeset has

		op := func(status int, body map[string]any) (anorak_service.FileOpResult, string) {
			body["branch"] = "main"
			resp := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/files", body), status)
			var res anorak_service.FileOpResult
			_ = json.Unmarshal(resp.Body.Bytes(), &res)
			return res, resp.Body.String()
		}
		made, _ := op(http.StatusOK, map[string]any{"op": "create", "path": "mcp/jira.yaml", "mcp": map[string]any{"url": "https://jira.example.com/mcp", "secret": "JIRA_TOKEN"}, "drafts": map[string]any{}})
		assert.Equal(t, "url: https://jira.example.com/mcp\nheaders:\n  Authorization: Bearer ${{ secrets.JIRA_TOKEN }}\n", made.Entries["mcp/jira.yaml"].Content)
		_, refused := op(http.StatusBadRequest, map[string]any{"op": "create", "path": "mcp/slack.yaml", "mcp": map[string]any{"url": "https://x"}, "drafts": map[string]any{}})
		assert.Contains(t, refused, "mcp/slack.yaml exists")
		_, refused = op(http.StatusBadRequest, map[string]any{"op": "create", "path": "mcp/wiki.yaml", "mcp": map[string]any{"url": "http://wiki", "secret": "T"}, "drafts": map[string]any{}})
		assert.Contains(t, refused, "uses a secret, so url must be https")

		edit := func(status int, body map[string]any) map[string]any {
			body["branch"], body["file"] = "main", "mcp/slack.yaml"
			var out map[string]any
			require.NoError(t, json.Unmarshal(writer.MakeRequest(t, NewRequestWithJSON(t, "POST", base+"/edit", body), status).Body.Bytes(), &out))
			return out
		}
		got := edit(http.StatusOK, map[string]any{"content": string(slack), "mcp_ops": []map[string]any{{"op": "set_header", "name": "X-Team", "value": "ops"}}})
		assert.Contains(t, got["content"], "  X-Team: ops\n")
		assert.Len(t, got["uses"], 2)
		got = edit(http.StatusBadRequest, map[string]any{"content": string(slack), "mcp_ops": []map[string]any{{"op": "set_field", "field": "url", "value": "http://mcp.example.com"}}})
		assert.Equal(t, "headers.Authorization", got["field"])
		edit(http.StatusBadRequest, map[string]any{"content": string(slack), "node_file_ops": []map[string]any{{"op": "set_meta", "field": "name", "value": "x"}}})

		_, refused = op(http.StatusBadRequest, map[string]any{"op": "delete", "path": "mcp/slack.yaml", "drafts": map[string]any{}})
		assert.Contains(t, refused, "nodes/triage.yaml uses it; notify.yaml uses it (node notify): remove that node first")
		renamed, _ := op(http.StatusOK, map[string]any{"op": "rename", "path": "mcp/slack.yaml", "to": "mcp/team-slack.yaml", "drafts": map[string]any{}})
		assert.Equal(t, "rename", renamed.Entries["mcp/team-slack.yaml"].Op)
		assert.Equal(t, strings.Replace(notify, "slack.", "team-slack.", 1), renamed.Entries["notify.yaml"].Content)
		assert.Equal(t, strings.Replace(triage, "slack.", "team-slack.", 1), renamed.Entries["nodes/triage.yaml"].Content)

		link := base + "/propose"
		blob := renamed.Entries["mcp/team-slack.yaml"].Blob
		resp := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "check": true, "files": []map[string]any{
			{"path": "mcp/slack.yaml", "op": "delete", "blob": blob},
		}}), http.StatusUnprocessableEntity)
		var invalid struct {
			Errors []anorak_service.ProposalFinding `json:"errors"`
		}
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &invalid))
		assert.Equal(t, []anorak_service.ProposalFinding{
			{File: "nodes/triage.yaml", Field: "runs.with.tools", Message: "names tools of mcp/slack.yaml, which these changes remove"},
			{File: "notify.yaml", Node: "notify", Field: "jobs.notify.with.tool", Message: "names tools of mcp/slack.yaml, which these changes remove"},
		}, invalid.Errors)
		files := []map[string]any{}
		for p, e := range renamed.Entries {
			if e != nil {
				files = append(files, map[string]any{"path": p, "op": e.Op, "from": e.From, "content": e.Content, "blob": e.Blob})
			}
		}
		resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "check": true, "files": files}), http.StatusOK)
		var check anorak_service.ProposalCheck
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
		assert.Len(t, check.Files, 3)
	})
}
