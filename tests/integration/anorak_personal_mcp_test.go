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
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPersonalMCPPages: a node using a sign-in: person server shows it on its Runs as card with the viewer's
// state and Connect; a node that failed for want of the connection is on its person's Home with Connect and Open run
// until they dismiss it.
func TestAnorakPersonalMCPPages(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		const file, address = "pipelines/notify.yaml", "https://mcp.slack.test/mcp"
		codeRepo, ciRepo, _ := newAnorakRepos(t, user2, "pmcp", map[string]string{
			file:             "on: workflow_call\njobs:\n  notify:\n    runs-on: anorak\n    steps:\n      - uses: anorak/tool@v1\n        with: {tool: slack.post_message, when-no-starter: user2}\n",
			"mcp/slack.yaml": "url: " + address + "\nsign-in: person\n",
		})
		enableAnorakAgents(t, codeRepo.ID) // also Home
		sess := loginUser(t, user2.Name)

		doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/"+ciRepo.FullName()+"/pipelines/"+file+"/notify"), http.StatusOK).Body)
		line := doc.Find(fmt.Sprintf(".pb-runs-as [data-mcp-server=%q]", address))
		require.Equal(t, 1, line.Length(), "the card lists the server the node signs in to as each person")
		assert.Contains(t, line.Text(), "You: not connected")
		connect, _ := line.Find("[data-mcp-connect]").Attr("data-mcp-connect")
		assert.Contains(t, connect, address)
		assert.Contains(t, doc.Find(".pb-runs-as").Text(), "Giving your OK lets this node send to slack as you when nobody starts the run.")

		require.NoError(t, anorak_model.AddMCPConnectNeed(ctx, &anorak_model.MCPConnectNeed{
			UserID: user2.ID, URL: address, Server: "slack", CIRepoID: ciRepo.ID, File: file, Node: "notify", CodeRepoID: codeRepo.ID,
		}))
		need := unittest.AssertExistsAndLoadBean(t, &anorak_model.MCPConnectNeed{UserID: user2.ID, Node: "notify"})
		body := sess.MakeRequest(t, NewRequest(t, "GET", "/user/agents/home"), http.StatusOK).Body.String()
		doc = NewHTMLParser(t, strings.NewReader(body))
		item := doc.Find(fmt.Sprintf("[data-mcp-need=%q]", address))
		require.Equal(t, 1, item.Length(), "Home lists the need")
		assert.Contains(t, body, "Needs your connection")
		assert.Contains(t, item.Text(), ciRepo.FullName()+" › notify › notify")
		connect, _ = item.Find("[data-mcp-connect]").Attr("data-mcp-connect")
		assert.Contains(t, connect, address)

		dismiss := fmt.Sprintf("/user/settings/agents/mcp/needs/%d/dismiss", need.ID)
		loginUser(t, "user4").MakeRequest(t, NewRequest(t, "POST", dismiss), http.StatusNotFound)
		sess.MakeRequest(t, NewRequest(t, "POST", dismiss), http.StatusOK)
		unittest.AssertNotExistsBean(t, &anorak_model.MCPConnectNeed{ID: need.ID})
		assert.NotContains(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user/agents/home"), http.StatusOK).Body.String(), "Needs your connection")
	})
}
