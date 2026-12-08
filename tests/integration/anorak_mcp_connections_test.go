// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/mcpfake"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakMCPConnections: Settings → Agents connects an MCP server through the provider's sign-in and back, the
// callback working once, lists it, and disconnects it, revoking at the provider; nobody else can disconnect it.
func TestAnorakMCPConnections(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	defer test.MockVariableValue(&setting.Security.AllowedHostList, "loopback")()
	f := mcpfake.New(t)
	base := anorak_service.MCPBaseTransport
	defer test.MockVariableValue(&anorak_service.MCPBaseTransport, func() *http.Transport {
		tr := base()
		tr.TLSClientConfig = f.TLSConfig()
		return tr
	})()
	sess := loginUser(t, "user2")
	doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents"), http.StatusOK).Body)
	AssertHTMLElement(t, doc, "#user-settings-agent-mcp", true)

	var started struct {
		Redirect string `json:"redirect"`
	}
	req := NewRequestWithValues(t, "POST", "/user/settings/agents/mcp/connect", map[string]string{"url": f.MCPURL(), "return_to": "/user/settings/agents?x=1"})
	DecodeJSON(t, sess.MakeRequest(t, req, http.StatusOK), &started)
	authorize, err := url.Parse(started.Redirect)
	require.NoError(t, err)
	callback, err := url.Parse(authorize.Query().Get("redirect_uri"))
	require.NoError(t, err)
	link := callback.Path + "?" + f.Approve(started.Redirect).Encode()

	resp := sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusSeeOther)
	assert.Equal(t, "/user/settings/agents?x=1", test.RedirectURL(resp))
	conn := unittest.AssertExistsAndLoadBean(t, &anorak_model.MCPConnection{OwnerID: 2, URL: f.MCPURL()})
	assert.Equal(t, anorak_model.MCPConnectionConnected, conn.Status)
	resp = sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusSeeOther)
	assert.Equal(t, "/user/settings/agents", test.RedirectURL(resp), "a used callback finds no sign-in")
	assert.Equal(t, 1, f.Stats().TokenCalls)

	var list struct {
		Connections []anorak_service.MCPConnectionView `json:"connections"`
	}
	DecodeJSON(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents/mcp"), http.StatusOK), &list)
	require.Len(t, list.Connections, 1)
	assert.Equal(t, f.MCPURL(), list.Connections[0].URL)

	disconnect := fmt.Sprintf("/user/settings/agents/mcp/%d/disconnect", conn.ID)
	loginUser(t, "user4").MakeRequest(t, NewRequest(t, "POST", disconnect), http.StatusNotFound)
	sess.MakeRequest(t, NewRequest(t, "POST", disconnect), http.StatusOK)
	assert.Len(t, f.Stats().Revoked, 1)
	conn = unittest.AssertExistsAndLoadBean(t, &anorak_model.MCPConnection{ID: conn.ID})
	assert.Equal(t, anorak_model.MCPConnectionDisconnected, conn.Status)
	assert.Empty(t, conn.AccessToken)
}
