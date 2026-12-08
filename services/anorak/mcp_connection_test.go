// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckMCPConnection(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	for _, s := range []struct {
		owner, repo int64
		name, value string
	}{{0, repo.ID, "MCP_TOKEN", mcpTestToken}, {repo.OwnerID, 0, "MCP_TOKEN", "owner-value"}, {repo.OwnerID, 0, "TEAM_KEY", "team-key"}} {
		_, err := secret_model.InsertEncryptedSecret(ctx, s.owner, s.repo, s.name, s.value, "")
		require.NoError(t, err)
	}
	names, err := MCPSecretNames(ctx, repo)
	require.NoError(t, err)
	assert.Equal(t, []MCPSecretName{{Name: "MCP_TOKEN"}, {Name: "TEAM_KEY", Owner: true}}, names, "a name both have is the repo's")

	srv, counts := mcpTestServer(t)
	trustMCPTestServer(t, srv)
	echo := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		id, _ := json.Marshal(req["id"])
		msg, _ := json.Marshal("unknown key " + r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32001,"message":%s}}`, id, msg)
	}))
	defer echo.Close()

	signIn := "headers:\n  Authorization: Bearer ${{ secrets.mcp_token }}\n"
	mcpToolCache.Purge()
	mcpToolCache.Add(mcpCacheKey(repo.ID, srv.URL+"/mcp", http.Header{"Authorization": {"Bearer " + mcpTestToken}}), []MCPToolView{{Name: "cached"}})
	checkOf := func(content string) *MCPCheck {
		c, err := CheckMCPConnection(ctx, nil, repo, repo, "mcp/team.yaml", []byte(content))
		require.NoError(t, err)
		return c
	}

	c := checkOf("url: " + srv.URL + "/mcp\n" + signIn)
	require.Empty(t, c.Error)
	assert.Equal(t, srv.Listener.Addr().String(), c.Host)
	assert.Equal(t, 5, c.Total)
	assert.Equal(t, []MCPCheckTool{{Name: "team.echo"}, {Name: "team.fail"}, {Name: "team.leaky"}, {Name: "team.lookup"}, {Name: "team.post", Write: true}}, c.Tools)
	checkOf("url: " + srv.URL + "/mcp\n" + signIn)
	assert.EqualValues(t, 2, counts.lists.Load(), "never read from the cache")
	assert.Equal(t, 1, mcpToolCache.Len(), "nor written to it")

	c = checkOf("url: " + echo.URL + "/mcp\n" + signIn)
	assert.Empty(t, c.Tools)
	assert.Contains(t, c.Error, "unknown key Bearer ***")
	assert.NotContains(t, c.Error, "et-token")

	for content, msg := range map[string]string{
		"url: ftp://x\n": "url must be an http or https address",
		"url: " + srv.URL + "/mcp\nheaders:\n  Authorization: Bearer ${{ secrets.GITHUB_TOKEN }}\n": "GITHUB_TOKEN",
		"url: " + srv.URL + "/mcp\nheaders:\n  Authorization: Bearer ${{ secrets.MISSING }}\n":      "uses secrets.MISSING, which user2/repo1 doesn't have",
	} {
		c := checkOf(content)
		assert.Empty(t, c.Tools, content)
		assert.Contains(t, c.Error, msg, content)
	}
	assert.EqualValues(t, 2, counts.lists.Load(), "a refused draft reaches no server")
}
