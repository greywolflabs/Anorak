// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/mcpfake"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

func TestCanonicalMCPURL(t *testing.T) {
	for in, want := range map[string]string{
		"HTTPS://MCP.Example.com:443":            "https://mcp.example.com/",
		"https://mcp.example.com/mcp/":           "https://mcp.example.com/mcp/",
		"https://mcp.example.com/mcp":            "https://mcp.example.com/mcp",
		"https://mcp.example.com:8443/a%2Fb?x=1": "https://mcp.example.com:8443/a%2Fb?x=1",
		"https://[::1]:443/mcp":                  "https://[::1]/mcp",
		"https://mcp.example.com/mcp?Tenant=A":   "https://mcp.example.com/mcp?Tenant=A",
	} {
		got, err := CanonicalMCPURL(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
	for _, bad := range []string{"http://x/mcp", "https://u:p@x/mcp", "https://x/mcp#f", "x/mcp", "", "https://x/a b"} {
		_, err := CanonicalMCPURL(bad)
		assert.Error(t, err, bad)
	}

	a, b := MCPIssuerKey("https://example.com/a/b"), MCPIssuerKey("https://example.com/a_b")
	assert.NotEqual(t, a, b, "colliding paths on one host")
	assert.True(t, strings.HasPrefix(a, "example.com-") && IsMCPIssuerKey(a), a)
	assert.Equal(t, MCPIssuerKey("https://Example.com/"), MCPIssuerKey("https://example.com"))
	assert.True(t, IsMCPIssuerKey(MCPIssuerKey("https://127.0.0.1:8443")))

	settings := setting.AppSubURL + "/user/settings/agents"
	for in, want := range map[string]string{
		setting.AppSubURL + "/org/repo/pipelines?x=1": setting.AppSubURL + "/org/repo/pipelines?x=1",
		"//evil.example/":       settings,
		"/\\evil.example":       settings,
		"/%2F%2Fevil.example":   settings,
		"https://evil.example/": settings,
		"":                      settings,
		"javascript:alert(1)":   settings,
	} {
		assert.Equal(t, want, SafeMCPReturnTo(in), in)
	}
}

func mcpOAuthFake(t *testing.T) *mcpfake.Server {
	f := mcpfake.New(t)
	trustMCPTestServer(t, f.Server) // every httptest TLS server shares one certificate
	return f
}

func withQuery(q url.Values, key, value string) url.Values {
	out := maps.Clone(q)
	if value == "" {
		out.Del(key)
	} else {
		out.Set(key, value)
	}
	return out
}

func expireMCPConnection(t *testing.T, id int64) {
	_, err := db.GetEngine(t.Context()).ID(id).Cols("expiry_unix").Update(&anorak_model.MCPConnection{ExpiryUnix: timeutil.TimeStampNow() - 10})
	require.NoError(t, err)
}

func connectMCPFake(t *testing.T, doer *user_model.User, f *mcpfake.Server) *anorak_model.MCPConnection {
	redirect, flow, err := StartMCPConnect(t.Context(), doer, MCPConnectRequest{URL: f.MCPURL()})
	require.NoError(t, err)
	require.NoError(t, FinishMCPConnect(t.Context(), doer, flow, flow.IssuerKey, f.Approve(redirect)))
	conn, err := anorak_model.GetMCPConnection(t.Context(), doer.ID, f.MCPURL())
	require.NoError(t, err)
	return conn
}

// TestMCPConnect: one registration per issuer, the callback's issuer path, iss and PKCE, overlapping sign-ins (the
// older writes nothing), replays, disabled accounts, refresh rotation under the lock, invalid_grant, disconnect with
// revoke, then reconnect.
func TestMCPConnect(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	f := mcpOAuthFake(t)
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

	redirect1, flow1, err := StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL(), ReturnTo: "/user/settings/agents"})
	require.NoError(t, err)
	redirect2, flow2, err := StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL()})
	require.NoError(t, err)
	assert.Equal(t, 1, f.Stats().Registrations, "one registration per issuer")
	q, _ := url.Parse(redirect2)
	assert.Equal(t, "S256", q.Query().Get("code_challenge_method"))
	assert.Equal(t, f.MCPURL(), q.Query().Get("resource"))
	assert.Equal(t, MCPCallbackURL(MCPIssuerKey(f.Issuer())), q.Query().Get("redirect_uri"))
	assert.Equal(t, "read offline_access", q.Query().Get("scope"))

	back1, back2 := f.Approve(redirect1), f.Approve(redirect2)
	for name, c := range map[string]struct {
		key string
		q   url.Values
	}{
		"another issuer's path":   {"evil.example-0123456789ab", back2},
		"iss of another issuer":   {flow2.IssuerKey, withQuery(back2, "iss", "https://evil.example")},
		"iss missing, advertised": {flow2.IssuerKey, withQuery(back2, "iss", "")},
		"refused at the provider": {flow2.IssuerKey, url.Values{"error": {"access_denied"}, "state": {flow2.State}}},
	} {
		var se *MCPSignInError
		assert.ErrorAs(t, FinishMCPConnect(ctx, doer, flow2, c.key, c.q), &se, name)
	}
	assert.Zero(t, f.Stats().TokenCalls, "nothing reached the token endpoint")

	wrong := *flow2
	wrong.Verifier = oauth2.GenerateVerifier()
	err = FinishMCPConnect(ctx, doer, &wrong, flow2.IssuerKey, back2)
	require.ErrorContains(t, err, "invalid_grant", "PKCE: the provider refuses another verifier")
	assert.NotContains(t, err.Error(), back2.Get("code"), "the provider's description is masked")

	assert.ErrorContains(t, FinishMCPConnect(ctx, doer, flow1, flow1.IssuerKey, back1), "newer sign-in", "the older of two sign-ins writes nothing")
	back2 = f.Approve(redirect2)
	require.NoError(t, FinishMCPConnect(ctx, doer, flow2, flow2.IssuerKey, back2))
	assert.ErrorContains(t, FinishMCPConnect(ctx, doer, flow2, flow2.IssuerKey, f.Approve(redirect2)), "newer sign-in", "a replay writes nothing")

	conn, err := anorak_model.GetMCPConnection(ctx, doer.ID, f.MCPURL())
	require.NoError(t, err)
	assert.Equal(t, anorak_model.MCPConnectionConnected, conn.Status)
	assert.NotContains(t, conn.AccessToken, "at-", "kept encrypted")
	cred, err := mcpPersonalToken(ctx, doer, f.MCPURL())
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(cred.Token, "at-"))
	assert.Equal(t, "Bearer ***", cred.Mask("Bearer "+cred.Token))

	_, flow3, err := StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL()})
	require.NoError(t, err)
	doer.IsActive = false
	require.NoError(t, user_model.UpdateUserCols(ctx, doer, "is_active"))
	assert.ErrorContains(t, FinishMCPConnect(ctx, doer, flow3, flow3.IssuerKey, url.Values{"code": {"x"}, "iss": {f.Issuer()}}), "can't sign in")
	doer.IsActive = true
	require.NoError(t, user_model.UpdateUserCols(ctx, doer, "is_active"))

	expireMCPConnection(t, conn.ID)
	tokens := make([]string, 2)
	var wg sync.WaitGroup
	for i := range tokens {
		wg.Go(func() {
			c, err := mcpPersonalToken(ctx, doer, f.MCPURL())
			if assert.NoError(t, err) {
				tokens[i] = c.Token
			}
		})
	}
	wg.Wait()
	assert.Equal(t, 1, f.Stats().Refreshes, "one refresh under the lock; the other reads its result")
	assert.Equal(t, tokens[0], tokens[1])
	assert.NotEqual(t, cred.Token, tokens[0])

	f.Set(func(s *mcpfake.Server) { s.FailRefresh = true })
	expireMCPConnection(t, conn.ID)
	_, err = mcpPersonalToken(ctx, doer, f.MCPURL())
	var nc *MCPNotConnectedError
	require.ErrorAs(t, err, &nc)
	assert.Contains(t, nc.Reason, "invalid_grant")
	assert.NotContains(t, nc.Reason, "rt-", "the refresh token is masked in the provider's description")
	views, err := ListMCPConnectionViews(ctx, doer)
	require.NoError(t, err)
	i := slices.IndexFunc(views, func(v MCPConnectionView) bool { return v.URL == f.MCPURL() })
	require.GreaterOrEqual(t, i, 0)
	assert.True(t, views[i].Broken, "Needs reconnecting")

	f.Set(func(s *mcpfake.Server) { s.FailRefresh = false })
	conn = connectMCPFake(t, doer, f)
	assert.Equal(t, anorak_model.MCPConnectionConnected, conn.Status, "Reconnect")
	redirect4, flow4, err := StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL()})
	require.NoError(t, err)
	require.NoError(t, DisconnectMCP(ctx, doer, conn.ID))
	assert.Len(t, f.Stats().Revoked, 1, "revoked at the provider")
	conn, err = anorak_model.GetMCPConnection(ctx, doer.ID, f.MCPURL())
	require.NoError(t, err)
	assert.Equal(t, anorak_model.MCPConnectionDisconnected, conn.Status)
	assert.Empty(t, conn.AccessToken+conn.RefreshToken)
	_, err = mcpPersonalToken(ctx, doer, f.MCPURL())
	require.ErrorAs(t, err, &nc)
	assert.ErrorContains(t, FinishMCPConnect(ctx, doer, flow4, flow4.IssuerKey, f.Approve(redirect4)), "newer sign-in", "a sign-in started before the disconnect writes nothing")
	assert.Equal(t, anorak_model.MCPConnectionConnected, connectMCPFake(t, doer, f).Status, "connect again after a disconnect")
	assert.ErrorIs(t, DisconnectMCP(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), conn.ID), util.ErrNotExist)
}

// TestMCPDiscovery: the spec's fallbacks, a document for another resource refused, an issuer with a path, servers
// that need an app, a confidential client's mix-up refused, and the egress policy.
func TestMCPDiscovery(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	f := mcpOAuthFake(t)
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

	f.Set(func(s *mcpfake.Server) { s.ChallengeMetadata = false })
	d, err := DiscoverMCPServer(ctx, f.MCPURL())
	require.NoError(t, err, "metadata at the endpoint's path")
	assert.Equal(t, canonicalIssuer(f.Issuer()), d.Issuer)
	assert.Equal(t, MCPCallbackURL(MCPIssuerKey(f.Issuer())), d.Callback)
	assert.False(t, d.NeedsClient)

	f.Set(func(s *mcpfake.Server) { s.PathMetadata, s.RootMetadata = false, true })
	_, err = DiscoverMCPServer(ctx, f.MCPURL())
	require.NoError(t, err, "metadata at the root, for the origin")

	f.Set(func(s *mcpfake.Server) { s.PathMetadata, s.Resource = true, "https://other.example/mcp" })
	_, err = DiscoverMCPServer(ctx, f.MCPURL())
	assert.ErrorContains(t, err, "another resource")

	f.Set(func(s *mcpfake.Server) { s.Resource, s.IssuerPath, s.Registration = "", "/tenant", false })
	d, err = DiscoverMCPServer(ctx, f.MCPURL())
	require.NoError(t, err, "an issuer with a path")
	assert.Equal(t, MCPCallbackURL(MCPIssuerKey(f.Issuer())), d.Callback)
	assert.True(t, d.NeedsClient, "no registration, and ROOT_URL isn't https")
	_, _, err = StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL()})
	assert.ErrorContains(t, err, "under Advanced")

	attacker := mcpfake.New(t)
	attacker.Set(func(s *mcpfake.Server) { s.AuthorizeURL, s.Registration = f.URL+"/authorize", false })
	redirect, flow, err := StartMCPConnect(ctx, doer, MCPConnectRequest{URL: attacker.MCPURL(), ClientID: "honest-app", ClientSecret: "honest-s3cret"})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(redirect, f.URL+"/authorize"))
	// the honest provider sends its code to its app's registered address: the honest issuer's callback
	err = FinishMCPConnect(ctx, doer, flow, MCPIssuerKey(f.Issuer()), f.Approve(redirect))
	var se *MCPSignInError
	assert.ErrorAs(t, err, &se)
	assert.Zero(t, attacker.Stats().TokenCalls, "the code and the app's secret never reach the other issuer")

	defer test.MockVariableValue(&setting.Security.AllowedHostList, "")()
	_, err = DiscoverMCPServer(ctx, f.MCPURL())
	require.ErrorAs(t, err, &se, "loopback isn't allowed by default")
	assert.Contains(t, se.Message, "ALLOWED_HOST_LIST")
}

// TestMCPFileClient: a server file's app reads its secret from the code repo's Actions secrets at connect and refresh,
// never copying it, and only for people with code write there.
func TestMCPFileClient(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	f := mcpOAuthFake(t)
	f.Set(func(s *mcpfake.Server) { s.ClientSecret, s.Registration = "file-s3cret", false })
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	ci := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	require.NoError(t, anorak_model.MarkPipelineRepo(ctx, ci))
	_, err := anorak_model.AddCILink(ctx, code.ID, ci.ID, doer.ID)
	require.NoError(t, err)
	_, err = secret_model.InsertEncryptedSecret(ctx, 0, code.ID, "APP_SECRET", "file-s3cret", "")
	require.NoError(t, err)

	ok, err := MayUseMCPFileClient(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), code, ci)
	require.NoError(t, err)
	assert.False(t, ok, "no code write on the code repo")

	as, err := discoverMCPAuth(ctx, f.MCPURL())
	require.NoError(t, err)
	server := &pipeline.MCPServer{Name: "app", URL: f.MCPURL(), SignIn: pipeline.SignInPerson, OAuth: &pipeline.MCPOAuth{ClientID: "file-app", ClientSecret: "APP_SECRET"}}
	client, err := fileMCPClient(ctx, doer, as, code.ID, &mcpFileServer{CIRepo: ci, Server: server, URL: f.MCPURL()})
	require.NoError(t, err)
	assert.Empty(t, client.ClientSecret, "a reference, never a copy")

	state, verifier := "file-state", oauth2.GenerateVerifier()
	conn, err := anorak_model.StartMCPConnection(ctx, doer.ID, f.MCPURL(), "app", flowHash(state))
	require.NoError(t, err)
	flow := &MCPFlow{
		State: state, Verifier: verifier, IssuerKey: as.IssuerKey, ConnID: conn.ID, Generation: conn.Generation, URL: f.MCPURL(),
		Name: "app", Resource: as.Resource, Issuer: canonicalIssuer(as.Issuer), TokenEndpoint: as.Meta.TokenEndpoint, ClientRef: client.ID,
		IssRequired: true, Created: time.Now().Unix(),
	}
	authorize := as.Meta.AuthorizationEndpoint + "?" + url.Values{
		"client_id": {"file-app"}, "redirect_uri": {MCPCallbackURL(as.IssuerKey)}, "state": {state}, "resource": {as.Resource},
		"code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)},
	}.Encode()
	require.NoError(t, FinishMCPConnect(ctx, doer, flow, as.IssuerKey, f.Approve(authorize)))

	_, err = db.DeleteByBean(ctx, &secret_model.Secret{RepoID: code.ID, Name: "APP_SECRET"})
	require.NoError(t, err)
	expireMCPConnection(t, conn.ID)
	_, err = mcpPersonalToken(ctx, doer, f.MCPURL())
	var nc *MCPNotConnectedError
	require.ErrorAs(t, err, &nc)
	assert.Contains(t, nc.Reason, "secrets.APP_SECRET isn't in", "a deleted secret fails the refresh")
}

// TestMCPPersonClient: a typed app is staged per sign-in, so an unfinished one leaves the connection's app alone; another
// app asks before replacing the connection.
func TestMCPPersonClient(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	f := mcpOAuthFake(t)
	f.Set(func(s *mcpfake.Server) { s.ClientSecret, s.Registration = "s1", false })
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	redirect, flow, err := StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL(), ClientID: "my-app", ClientSecret: "s1"})
	require.NoError(t, err)
	require.NoError(t, FinishMCPConnect(ctx, doer, flow, flow.IssuerKey, f.Approve(redirect)))

	_, _, err = StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL(), ClientID: "my-app", ClientSecret: "typo"})
	require.NoError(t, err, "the same app asks nothing")
	conn, err := anorak_model.GetMCPConnection(ctx, doer.ID, f.MCPURL())
	require.NoError(t, err)
	expireMCPConnection(t, conn.ID)
	_, err = mcpPersonalToken(ctx, doer, f.MCPURL())
	require.NoError(t, err, "the unfinished sign-in's secret replaced nothing")

	_, _, err = StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL(), ClientID: "other-app", ClientSecret: "s1"})
	var re *MCPReplaceError
	require.ErrorAs(t, err, &re)
	assert.Contains(t, re.Message, "through your own app")
	agreed := re.Token
	_, _, err = StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL(), ClientID: "third-app", ClientSecret: "s1", Replace: agreed})
	require.ErrorAs(t, err, &re, "agreeing to replace through other-app doesn't cover third-app")
	_, _, err = StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL(), ClientID: "other-app", ClientSecret: "s1", Replace: agreed})
	require.NoError(t, err)
	assert.Equal(t, "https://h.example/mcp", MCPLogURL("https://h.example/mcp?key=s3cret"))
}

// TestSweepMCPConnections: an unfinished sign-in survives the sweep while it could still finish, then goes; a
// disabled account's connections go.
func TestSweepMCPConnections(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	f := mcpOAuthFake(t)
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

	redirect, flow, err := StartMCPConnect(ctx, doer, MCPConnectRequest{URL: f.MCPURL()})
	require.NoError(t, err)
	require.NoError(t, SweepMCPConnections(ctx))
	unittest.AssertExistsAndLoadBean(t, &anorak_model.MCPConnection{ID: flow.ConnID})
	_, err = db.GetEngine(ctx).Exec("UPDATE anorak_mcp_connection SET updated_unix = ? WHERE id = ?", time.Now().Add(-2*time.Hour).Unix(), flow.ConnID)
	require.NoError(t, err)
	require.NoError(t, SweepMCPConnections(ctx))
	unittest.AssertNotExistsBean(t, &anorak_model.MCPConnection{ID: flow.ConnID})
	assert.Error(t, FinishMCPConnect(ctx, doer, flow, flow.IssuerKey, f.Approve(redirect)), "a swept sign-in writes nothing")

	conn := connectMCPFake(t, doer, f)
	doer.IsActive = false
	require.NoError(t, user_model.UpdateUserCols(ctx, doer, "is_active"))
	require.NoError(t, SweepMCPConnections(ctx))
	unittest.AssertNotExistsBean(t, &anorak_model.MCPConnection{ID: conn.ID})
	doer.IsActive = true
	require.NoError(t, user_model.UpdateUserCols(ctx, doer, "is_active"))
}
