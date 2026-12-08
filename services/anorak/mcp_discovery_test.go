// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListMCPTools(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	mcpToolCache.Purge()
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	for _, s := range []struct {
		owner, repo int64
		name, value string
	}{{0, repo1.ID, "MCP_TOKEN", mcpTestToken}, {0, repo2.ID, "MCP_TOKEN", mcpTestToken}, {repo1.OwnerID, 0, "TEAM_KEY", "team-key"}, {0, repo1.ID, "LEAK", "tok3nvalue"}} {
		_, err := secret_model.InsertEncryptedSecret(ctx, s.owner, s.repo, s.name, s.value, "")
		require.NoError(t, err)
	}

	schema := func(s string) map[string]any {
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(s), &m))
		return m
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	nothing := func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	}
	s.AddTool(&mcp.Tool{
		Name: "post_message", Title: "Post message",
		InputSchema: schema(`{"type":"object","required":["text","channel"],"$defs":{"kind":{"type":"string","enum":["a","b"]}},"properties":{
			"channel":{"type":"string","description":"Channel ID"},"text":{"type":"string"},"kind":{"$ref":"#/$defs/kind"},"count":{"type":"integer"},
			"loud":{"type":"boolean"},"tags":{"type":"array"},"meta":{"type":"object"},"tool":{"type":"string"}}}`),
		OutputSchema: schema(`{"type":"object","properties":{"ts":{"type":"string"},"bad name":{"type":"string"}}}`),
	}, nothing)
	s.AddTool(&mcp.Tool{Name: "lookup", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: schema(`{"type":"object","required":["tool"]}`)}, nothing)
	s.AddTool(&mcp.Tool{Name: "leaky", Description: "Uses " + mcpTestToken, InputSchema: map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string", "description": mcpTestToken}}}}, nothing)
	s.AddTool(&mcp.Tool{Name: "secret_optional", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"x" + mcpTestToken: map[string]any{"type": "string"}, "q": map[string]any{"type": "string"}}}}, nothing)
	s.AddTool(&mcp.Tool{Name: "secret_required", InputSchema: map[string]any{"type": "object", "required": []any{mcpTestToken}}}, nothing)
	var lists atomic.Int32
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+mcpTestToken || r.Header.Get("X-Team") != "team-key" {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"tools/list"`)) {
			lists.Add(1)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	trustMCPTestServer(t, srv)
	gone := httptest.NewTLSServer(http.NotFoundHandler())
	gone.Close()

	headers := "headers:\n  Authorization: Bearer ${{ secrets.MCP_TOKEN }}\n  X-Team: ${{ secrets.team_key }}\n"
	files := map[string]string{
		"mcp/team.yaml":      "url: " + srv.URL + "/mcp\n" + headers,
		"mcp/nosecret.yaml":  "url: " + srv.URL + "/mcp\nheaders:\n  Authorization: Bearer ${{ secrets.MISSING }}\n",
		"mcp/broken.yaml":    "url: ftp://x\n",
		"mcp/gone.yaml":      "url: " + gone.URL + "/mcp\n" + headers,
		"mcp/wrongkey.yaml":  "url: " + srv.URL + "/mcp\nheaders:\n  Authorization: Bearer ${{ secrets.TEAM_KEY }}\n",
		"mcp/othername.yaml": "url: " + srv.URL + "/mcp\n" + headers,
	}
	read := func(p string) ([]byte, error) {
		if c, ok := files[p]; ok {
			return []byte(c), nil
		}
		return nil, util.NewNotExistErrorf("%s isn't at this commit", p)
	}
	list := func(repo *repo_model.Repository, server string) *MCPToolList {
		l, err := ListMCPTools(ctx, nil, repo, repo, read, server)
		require.NoError(t, err)
		return l
	}

	l := list(repo1, "team")
	require.Empty(t, l.Error)
	require.Len(t, l.Tools, 5)
	assert.Equal(t, []string{"team.leaky", "team.lookup", "team.post_message", "team.secret_optional", "team.secret_required"}, []string{l.Tools[0].Name, l.Tools[1].Name, l.Tools[2].Name, l.Tools[3].Name, l.Tools[4].Name})
	for _, named := range l.Tools[3:] {
		assert.Equal(t, "a field's name holds a secret", named.Problem, named.Name)
		assert.Empty(t, named.Fields, named.Name)
	}
	post := l.Tools[2]
	assert.Equal(t, "Post message", post.Title)
	assert.True(t, post.Write)
	assert.Equal(t, []pipeline.ToolField{
		{Name: "text", Type: pipeline.InputString, Required: true},
		{Name: "channel", Description: "Channel ID", Type: pipeline.InputString, Required: true},
		{Name: "count", Type: pipeline.InputNumber},
		{Name: "kind", Type: pipeline.InputChoice, Choices: []string{"a", "b"}},
		{Name: "loud", Type: pipeline.InputBoolean},
		{Name: "meta", Description: "(JSON)", Type: pipeline.InputText},
		{Name: "tags", Description: "(texts separated by commas, or a JSON list)", Type: pipeline.InputList},
	}, post.Fields, "required first, the node's own tool input left out")
	assert.Equal(t, []string{"text", "ts"}, post.Outputs)
	lookup := l.Tools[1]
	assert.False(t, lookup.Write)
	assert.Nil(t, lookup.Outputs, "no outputSchema: its outputs depend on the answer")
	assert.Equal(t, "it needs a field named tool, which a tool node keeps for itself", lookup.Problem)
	b, err := json.Marshal(l)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "et-token", "secrets masked in descriptions and schemas")
	assert.Equal(t, "Uses ***", l.Tools[0].Description)
	assert.EqualValues(t, 1, lists.Load())

	assert.Equal(t, "othername.post_message", list(repo1, "othername").Tools[2].Name, "a cached list is named after the file asking")
	assert.EqualValues(t, 1, lists.Load(), "same code repo, url and headers: cached")
	require.Empty(t, list(repo2, "team").Error)
	assert.EqualValues(t, 2, lists.Load(), "another code repo lists again")

	// tools whose names hold a secret are dropped, but still count against the limit, across pages
	paged := mcp.NewServer(&mcp.Implementation{Name: "paged"}, &mcp.ServerOptions{PageSize: 100})
	for i := range mcpMaxTools + 1 {
		paged.AddTool(&mcp.Tool{Name: fmt.Sprintf("leak_tok3nvalue_%d", i), InputSchema: map[string]any{"type": "object"}}, nothing)
	}
	pagedSrv := httptest.NewTLSServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return paged }, nil))
	defer pagedSrv.Close()
	files["mcp/paged.yaml"] = "url: " + pagedSrv.URL + "/mcp\nheaders:\n  X-Leak: ${{ secrets.LEAK }}\n"
	l = list(repo1, "paged")
	assert.Empty(t, l.Tools)
	assert.Equal(t, fmt.Sprintf("paged lists over %d tools", mcpMaxTools), l.Error)

	for server, msg := range map[string]string{
		"nosecret": "mcp/nosecret.yaml uses secrets.MISSING, which user2/repo1 doesn't have",
		"broken":   "mcp/broken.yaml: url must be an http or https address",
		"gone":     "Anorak couldn't reach " + gone.URL + "/mcp",
		"wrongkey": "Anorak couldn't reach " + srv.URL + "/mcp",
		"absent":   "mcp/absent.yaml isn't at this commit",
	} {
		l := list(repo1, server)
		assert.Empty(t, l.Tools, server)
		assert.Contains(t, l.Error, msg, server)
		assert.NotContains(t, l.Error, "team-key", server)
	}
}
